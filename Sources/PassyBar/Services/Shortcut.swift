import AppKit
import Carbon.HIToolbox

/// One key combination, stored by the key codes the system hands us.
///
/// Kept as three plain defaults rather than an encoded blob: a capture or a person can write
/// `defaults write ai.passy.bar passy.shortcut.display "⌥⌘P"` and see the row filled in, and a
/// stored shortcut that will not decode is worse than no shortcut at all.
struct PanelShortcut: Equatable {
    var keyCode: UInt16
    /// `NSEvent.ModifierFlags`, so the reader and the recorder speak the same language.
    var modifiers: UInt
    var display: String

    static let keyCodeDefault = "passy.shortcut.keyCode"
    static let modifiersDefault = "passy.shortcut.modifiers"
    static let displayDefault = "passy.shortcut.display"

    /// What the system passes to `RegisterEventHotKey`.
    var carbonModifiers: UInt32 {
        let flags = NSEvent.ModifierFlags(rawValue: modifiers)
        var out: UInt32 = 0
        if flags.contains(.command) { out |= UInt32(cmdKey) }
        if flags.contains(.option) { out |= UInt32(optionKey) }
        if flags.contains(.control) { out |= UInt32(controlKey) }
        if flags.contains(.shift) { out |= UInt32(shiftKey) }
        return out
    }

    /// A shortcut needs a modifier: a bare key would be swallowed from every app on the Mac.
    var isUsable: Bool {
        !display.isEmpty && carbonModifiers != 0
    }

    /// `⌥⌘P`, in the order macOS prints modifiers.
    static func display(for event: NSEvent) -> String {
        var out = ""
        let flags = event.modifierFlags
        if flags.contains(.control) { out += "⌃" }
        if flags.contains(.option) { out += "⌥" }
        if flags.contains(.shift) { out += "⇧" }
        if flags.contains(.command) { out += "⌘" }
        return out + (title(for: event))
    }

    /// The key's name, without asking a keyboard layout we do not know: printable keys answer
    /// with their own character, and the rest have names the menu bar already uses.
    static func title(for event: NSEvent) -> String {
        let special: [UInt16: String] = [
            36: "Return", 48: "Tab", 49: "Space", 51: "Delete", 53: "Esc",
            115: "Home", 116: "Page Up", 117: "Delete Forward", 119: "End",
            121: "Page Down", 123: "Left", 124: "Right", 125: "Down", 126: "Up",
            122: "F1", 120: "F2", 99: "F3", 118: "F4", 96: "F5", 97: "F6",
            98: "F7", 100: "F8", 101: "F9", 109: "F10", 103: "F11", 111: "F12"
        ]
        if let name = special[event.keyCode] { return name }
        guard let characters = event.charactersIgnoringModifiers, !characters.isEmpty else {
            return "Key \(event.keyCode)"
        }
        // Uppercase for a letter, and the character itself for a digit or punctuation.
        return characters.uppercased()
    }
}

/// The system-wide combination that opens the panel, and the one object allowed to own it.
///
/// Carbon's `RegisterEventHotKey` rather than a global key monitor: the monitor needs the
/// Accessibility permission, and a menubar panel that asks for it before its shortcut works
/// reads as broken. A hot key is granted to the app itself and needs nothing.
@MainActor
final class ShortcutStore: ObservableObject {
    static let shared = ShortcutStore()

    @Published private(set) var shortcut: PanelShortcut?
    /// Why the system refused it, when it did. A row that says it recorded a combination which
    /// does nothing is worse than one that says the combination is taken.
    @Published private(set) var problem: String?

    /// Called on the main thread when the combination is pressed.
    var onTrigger: (() -> Void)?

    private var hotKey: EventHotKeyRef?
    private var handler: EventHandlerRef?
    private let signature: OSType = 0x50535359 // "PSSY"

    private init() {
        shortcut = Self.read()
        // Installed once, before the first registration: the handler answers by signature, so
        // a shortcut that is replaced reuses it rather than stacking a second one.
        installHandler()
        register()
    }

    /// Read the row's value without starting the hot key, for a capture or a test.
    static func read() -> PanelShortcut? {
        let defaults = UserDefaults.standard
        guard defaults.object(forKey: PanelShortcut.keyCodeDefault) != nil else { return nil }
        let shortcut = PanelShortcut(
            keyCode: UInt16(defaults.integer(forKey: PanelShortcut.keyCodeDefault)),
            modifiers: UInt(defaults.integer(forKey: PanelShortcut.modifiersDefault)),
            display: defaults.string(forKey: PanelShortcut.displayDefault) ?? ""
        )
        return shortcut.isUsable ? shortcut : nil
    }

    func set(_ shortcut: PanelShortcut?) {
        let defaults = UserDefaults.standard
        if let shortcut, shortcut.isUsable {
            defaults.set(Int(shortcut.keyCode), forKey: PanelShortcut.keyCodeDefault)
            defaults.set(Int(shortcut.modifiers), forKey: PanelShortcut.modifiersDefault)
            defaults.set(shortcut.display, forKey: PanelShortcut.displayDefault)
            self.shortcut = shortcut
        } else {
            defaults.removeObject(forKey: PanelShortcut.keyCodeDefault)
            defaults.removeObject(forKey: PanelShortcut.modifiersDefault)
            defaults.removeObject(forKey: PanelShortcut.displayDefault)
            self.shortcut = nil
        }
        register()
    }

    /// Asks the system for the combination, or gives it back. Called on every change: a hot
    /// key that is already held cannot be registered twice, and one that is dropped keeps
    /// answering until it is unregistered.
    private func register() {
        if let hotKey {
            UnregisterEventHotKey(hotKey)
            self.hotKey = nil
        }
        problem = nil
        guard let shortcut, shortcut.isUsable else { return }
        var ref: EventHotKeyRef?
        let id = EventHotKeyID(signature: signature, id: 1)
        let status = RegisterEventHotKey(
            UInt32(shortcut.keyCode),
            shortcut.carbonModifiers,
            id,
            GetApplicationEventTarget(),
            0,
            &ref
        )
        // A conflict is the system's to report: the combination belongs to another app, and
        // the row will show it recorded but the key will not answer. Nothing to undo here.
        if status != noErr {
            // The one failure a person can act on: another app already owns the combination.
            problem = status == eventHotKeyExistsErr
                ? "That combination is already taken by another app."
                : "The system would not register that combination."
        }
        if status == noErr { hotKey = ref }
    }

    private func installHandler() {
        var spec = EventTypeSpec(
            eventClass: OSType(kEventClassKeyboard),
            eventKind: UInt32(kEventHotKeyPressed)
        )
        let userData = Unmanaged.passUnretained(self).toOpaque()
        InstallEventHandler(
            GetApplicationEventTarget(),
            { _, event, userData in
                guard let event, let userData else { return OSStatus(eventNotHandledErr) }
                var pressed = EventHotKeyID()
                let status = GetEventParameter(
                    event,
                    EventParamName(kEventParamDirectObject),
                    EventParamType(typeEventHotKeyID),
                    nil,
                    MemoryLayout<EventHotKeyID>.size,
                    nil,
                    &pressed
                )
                guard status == noErr else { return status }
                let store = Unmanaged<ShortcutStore>.fromOpaque(userData).takeUnretainedValue()
                guard pressed.signature == store.signature else { return OSStatus(eventNotHandledErr) }
                DispatchQueue.main.async { store.onTrigger?() }
                return noErr
            },
            1,
            &spec,
            userData,
            &handler
        )
    }
}
