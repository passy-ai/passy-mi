import SwiftUI
import AppKit
import Carbon.HIToolbox

/// Menubar-only app: no Dock icon, no window, no ⌘-Tab entry.
///
/// `LSUIElement` in Info.plist is the load-bearing bit; `setActivationPolicy`
/// below is belt-and-braces for the case where the bundle launches the binary
/// directly during development.
@main
struct PassyBarApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate

    var body: some Scene {
        // No WindowGroup: the popover is hosted by the status item, not a scene.
        Settings { EmptyView() }
    }
}

@MainActor
final class AppDelegate: NSObject, NSApplicationDelegate, NSPopoverDelegate {
    private var statusItem: NSStatusItem!
    private var popover: NSPopover!
    private var refreshTimer: Timer?
    private var captureTo: String?
    private var backdropWindow: NSWindow?
    private var statusMenu: StatusMenuController?
    /// When the transient popover last began closing. A click on the status item while the
    /// popover is open closes it on mouse-down, and the mouse-up action used to see a closed
    /// popover and open it again. Ignore that same click.
    private var popoverClosedAt = CFAbsoluteTimeGetCurrent() - 1
    /// The local gateway. One controller for the process, not for the popover: the
    /// popover is rebuilt whenever it opens, and a gateway that restarted with it would
    /// lose its port and drop every agent's next request.
    private let gateway = GatewayController()

    /// The panel's data, built and filled before the panel exists.
    ///
    /// It used to be created by the popover and loaded by the popover's own `.task`, so
    /// nothing was read until the first click. Everything the first click then showed was
    /// fetched while the person was looking at it: eleven endpoints across six vendors, with
    /// the first plan read costing close to two seconds on its own, behind a panel that had
    /// nothing to draw. That is the "takes ages the first time" after every install.
    ///
    /// Owned here instead, so the reads start with the app rather than with the window. The
    /// panel attaches to this instance, finds everything fresh, and draws on the first frame.
    private let store = UsageStore()

    func applicationDidFinishLaunching(_ notification: Notification) {
        // A capture should not depend on the appearance the app was last left in — the
        // point of photographing glass is the glass. The store reads this key when the
        // popover is built, so it has to be set before anything is created.
        if CommandLine.arguments.contains("--capture"),
           let i = CommandLine.arguments.firstIndex(of: "--theme"),
           i + 1 < CommandLine.arguments.count,
           Passy.Theme(rawValue: CommandLine.arguments[i + 1]) != nil {
            UserDefaults.standard.set(CommandLine.arguments[i + 1], forKey: "passy.theme")
        }

        // A lid setting this app wrote and did not get to undo, from a crash or a kill. First
        // thing on every launch, including the ones that only print and exit.
        StayAwake.shared.reconcile()

        // The one property the settings document has to keep: a save through this side
        // cannot drop a field the gateway wrote. Prints and exits, so it can run against the
        // real file without starting anything.
        if CommandLine.arguments.contains("--check-settings") {
            let dropped = GatewayController.droppedPaths()
            if dropped.isEmpty {
                print("settings round-trip: nothing lost")
            } else {
                print("settings round-trip: would drop \(dropped.joined(separator: ", "))")
            }
            NSApp.terminate(nil)
            return
        }

        // `--shortcut-selftest` proves the hot key reaches the panel without pressing it: a
        // synthetic key cannot be posted without the Accessibility permission, but the event
        // the system would deliver can be handed to the app's own target. Prints and exits.
        if CommandLine.arguments.contains("--shortcut-selftest") {
            runShortcutSelfTest()
            return
        }

        // `--awake-selftest` proves the coffee switch really holds the machine: it starts the
        // same path the button starts, then reads back the system's own assertions rather than
        // trusting the flag it just set. Prints and exits.
        if CommandLine.arguments.contains("--awake-selftest") {
            runAwakeSelfTest()
            return
        }

        // Snapshot mode renders one PNG and exits; it never builds a status item.
        if Snapshot.runIfRequested() { return }
        NSApp.setActivationPolicy(.accessory)
        // The gateway starts with the app and stops with it. That is the whole merge:
        // there is no second status item to open, and no "start the gateway" step —
        // agents pointed at the base URL work because the panel is running.
        Task {
            await gateway.start()
            await warmPanelData()
        }
        buildStatusItem()
        buildPopover()
        // The system-wide combination from Settings. Registered after the status item exists:
        // it opens the same panel a click does, and there is nothing to open before that.
        ShortcutStore.shared.onTrigger = { [weak self] in self?.toggle(animated: false) }

        // `--capture <path>` opens the popover for real and screenshots the
        // window, then exits. This is the only way to see what the panel actually
        // looks like composited with the desktop: an offscreen render has no
        // window behind it, so NSVisualEffectView can't sample anything and
        // returns flat grey no matter what the material says.
        if let i = CommandLine.arguments.firstIndex(of: "--capture"),
           i + 1 < CommandLine.arguments.count {
            captureTo = CommandLine.arguments[i + 1]
            // A capture run must not be able to outlive itself. Every path here
            // ends in terminate: the normal one after the screenshot, and a
            // watchdog in case the popover never reaches a presentable state.
            // A diagnostic that can hang is a diagnostic that holds a menubar
            // window open over the user's screen with no way to dismiss it.
            DispatchQueue.main.asyncAfter(deadline: .now() + 20) {
                NSApp.terminate(nil)
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + 2.5) { [weak self] in
                self?.toggle()
                DispatchQueue.main.asyncAfter(deadline: .now() + 9.0) { self?.capture() }
            }
        }

        // `--show-only <seconds>` opens the panel and holds it, so an outside
        // `screencapture` can photograph it *as the window server composites it*.
        // The built-in capture renders the window's contents and therefore cannot see
        // the bezel or its arrow — which is exactly the region a real screenshot shows.
        if let i = CommandLine.arguments.firstIndex(of: "--show-only"),
           i + 1 < CommandLine.arguments.count,
           let seconds = Double(CommandLine.arguments[i + 1]) {
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) { [weak self] in
                self?.toggle()
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + seconds) {
                NSApp.terminate(nil)
            }
        }

        // `--panel-timing` opens and closes the panel three times and prints how long each
        // transition took. "It feels slow" is not something to tune against.
        if CommandLine.arguments.contains("--panel-timing") {
            // `--panel-timing-smooth` times the click path, which fades on purpose.
            let smooth = CommandLine.arguments.contains("--panel-timing-smooth")
            var rounds = 0
            func step(_ label: String, since: CFAbsoluteTime, want shown: Bool, next: @escaping () -> Void) {
                let deadline = Date().addingTimeInterval(5)
                while self.popover.isShown != shown, Date() < deadline {
                    RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.002))
                }
                let ms = (CFAbsoluteTimeGetCurrent() - since) * 1000
                FileHandle.standardError.write(
                    Data(String(format: "%@ %.1fms shown=%@\n", label, ms, self.popover.isShown ? "yes" : "no").utf8)
                )
                next()
            }
            func round() {
                rounds += 1
                if rounds > 3 { NSApp.terminate(nil); return }
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.4) {
                    let start = CFAbsoluteTimeGetCurrent()
                    self.toggle(animated: smooth)
                    step(smooth ? "open  smooth" : "open  fast", since: start, want: true) {
                        let closeStart = CFAbsoluteTimeGetCurrent()
                        self.toggle(animated: smooth)
                        step(smooth ? "close smooth" : "close fast", since: closeStart, want: false) { round() }
                    }
                }
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + 1.0) { round() }
        }

        // `--report-focus` names what took the keyboard once the panel is open. A hot key
        // opens the window without a click, and "which control has focus" is otherwise only
        // visible by typing into whatever it is.
        if CommandLine.arguments.contains("--report-focus") {
            DispatchQueue.main.asyncAfter(deadline: .now() + 3.0) { [weak self] in
                guard let window = self?.popover.contentViewController?.view.window else {
                    FileHandle.standardError.write(Data("focus: no window\n".utf8))
                    NSApp.terminate(nil)
                    return
                }
                let responder = window.firstResponder
                let name = responder.map { String(describing: type(of: $0)) } ?? "nil"
                FileHandle.standardError.write(Data(("focus: " + name + "\n").utf8))
                NSApp.terminate(nil)
            }
        }

        // `--dump-popover-views` prints the window's view tree. The popover's bezel
        // and its arrow are drawn by AppKit, not by this app, so the only way to know
        // what paints the notch — and whether it can be told to paint otherwise — is
        // to look at what is actually in the window.
        if CommandLine.arguments.contains("--dump-popover-views") {
            DispatchQueue.main.asyncAfter(deadline: .now() + 3.0) {
                if let window = self.popover.contentViewController?.view.window {
                    print("[dump] superview chain")
                    Self.dump(window.contentView?.superview ?? window.contentView, depth: 0)
                    print("[dump] bezel")
                    Self.reportBezelTint(window.contentView)
                    print("window backgroundColor=\(String(describing: window.backgroundColor)) isOpaque=\(window.isOpaque) appearance=\(String(describing: window.appearance?.name))")
                }
                NSApp.terminate(nil)
            }
        }

        // A menubar dashboard that only updates when you look at it is a toy;
        // poll on a slow cadence so the number is right when opened.
        refreshTimer = Timer.scheduledTimer(withTimeInterval: 60, repeats: true) { _ in
            Task { @MainActor in
                NotificationCenter.default.post(name: .passyRefreshTick, object: nil)
            }
        }
    }

    /// Reports the bezel's tint, so "the arrow is still the wallpaper" can be answered
    /// with a value instead of an opinion about a screenshot.
    private static func reportBezelTint(_ view: NSView?) {
        guard let frame = view?.superview else { return }
        for sub in frame.subviews where String(describing: type(of: sub)).contains("Glass") {
            guard sub.responds(to: Selector(("tintColor"))) else {
                print("bezel tint=unsupported by this AppKit")
                continue
            }
            print("bezel tint=\(String(describing: sub.value(forKey: "tintColor")))")
        }
    }

    private static func dump(_ view: NSView?, depth: Int) {
        guard let view, depth < 12 else { return }
        let pad = String(repeating: "  ", count: depth)
        var line = "\(pad)\(type(of: view)) frame=\(view.frame) hid=\(view.isHidden)"
        if let layer = view.layer {
            line += " layer=\(type(of: layer)) bg=\(String(describing: layer.backgroundColor))"
            // The 1 pt rim around the panel: if it is a layer border, this says so and
            // which view owns it, which is the whole difference between "AppKit drew an
            // edge we cannot remove" and "we drew one and forgot".
            if layer.borderWidth != 0 {
                line += " border=\(layer.borderWidth)/\(String(describing: layer.borderColor))"
            }
            if let material = view as? NSVisualEffectView {
                line += " material=\(material.material.rawValue) state=\(material.state.rawValue)"
            }
        }
        print(line)
        for sub in view.subviews { dump(sub, depth: depth + 1) }
    }

    /// Screenshot the popover's own window, exactly as composited on screen.
    /// A backdrop to photograph glass against: a full-screen window showing an image, behind
    /// the panel, inside this process. The desktop here is a flat charcoal, so a material
    /// has nothing to show through it — which makes "is this glass?" unanswerable on it.
    private func showBackdrop(_ path: String) {
        guard let image = NSImage(contentsOfFile: path), let screen = NSScreen.main else { return }
        let window = NSWindow(
            contentRect: screen.frame, styleMask: [.borderless], backing: .buffered, defer: false
        )
        window.level = .normal
        window.ignoresMouseEvents = true
        window.isOpaque = true
        let view = NSImageView(frame: screen.frame)
        view.image = image
        view.imageScaling = .scaleProportionallyUpOrDown
        window.contentView = view
        window.orderFrontRegardless()
        backdropWindow = window
    }

    private func capture() {
        defer { NSApp.terminate(nil) }
        guard let captureTo,
              let window = popover.contentViewController?.view.window,
              let view = window.contentView
        else { return }

        // Render the window (not just the content view) with an opaque fill
        // underneath. `NSVisualEffectView` samples its backdrop from the window
        // server at draw time, so drawing the *window* through a bitmap context
        // picks up the material it is actually compositing — whereas
        // `cacheDisplay` on a subview re-runs the SwiftUI tree with no backdrop
        // and returns flat grey.
        // `--capture-bezel` includes the popover frame, so the bezel and its arrow are
        // in the image. The window's own contents stop at the 13pt inset, which is why
        // the ordinary capture can never show the thing being complained about.
        let subject = CommandLine.arguments.contains("--capture-bezel")
            ? (view.superview ?? view)
            : view
        // A capture should not depend on the appearance the app was last left in: the
        // point of photographing glass is the glass, and the persisted preference gets
        // written back by whatever instance quit last.
        // Our own window, through the window server: the only way to get the material as
        // it is actually composited, because `cacheDisplay` inside the process cannot see
        // the backdrop that `NSVisualEffectView` samples. Capturing our own window needs
        // no Screen Recording permission; capturing someone else's would.
        if let i = CommandLine.arguments.firstIndex(of: "--capture-backdrop"),
           i + 1 < CommandLine.arguments.count {
            showBackdrop(CommandLine.arguments[i + 1])
            // Let the window server composite it before the popover is photographed over it.
            RunLoop.current.run(until: Date().addingTimeInterval(0.5))
        }

        if CommandLine.arguments.contains("--capture-desktop") {
            // The whole point is the desktop *behind* the panel, so the capture has to be
            // of the screen, not of our window in isolation — a window capture of a
            // behind-window material has no backdrop to sample and comes back grey, which
            // is exactly the question being asked.
            let screen = window.screen ?? NSScreen.main
            // `--capture-screen` takes the whole display instead of the panel's own
            // corners: the question "does this look like glass" is really "does the
            // desktop show through", which needs desktop in the frame.
            let frame = CommandLine.arguments.contains("--capture-screen")
                ? (screen?.frame ?? window.frame)
                : window.frame.insetBy(dx: -16, dy: -16)
            let flipped = CGRect(
                x: frame.minX,
                y: (screen?.frame.height ?? 0) - frame.maxY,
                width: frame.width,
                height: frame.height
            )
            let image = CGWindowListCreateImage(
                flipped, .optionOnScreenOnly, kCGNullWindowID, [.bestResolution]
            )
            if let image {
                let rep = NSBitmapImageRep(cgImage: image)
                let data = rep.representation(using: .png, properties: [:])
                if let data { try? data.write(to: URL(fileURLWithPath: captureTo)) }
                print("captured \(captureTo) window=\(window.windowNumber) server=\(image.width)x\(image.height)")
                return
            }
            print("screen capture unavailable: grant Screen Recording to PassyBar.app; falling back")
        }
        guard let data = compositeWindow(window, subject) else { return }
        try? data.write(to: URL(fileURLWithPath: captureTo))
        print("captured \(captureTo) window=\(window.windowNumber)")
    }

    /// Composite the window over a stand-in desktop and return PNG data.
    private func compositeWindow(_ window: NSWindow, _ view: NSView) -> Data? {
        let bounds = view === window.contentView ? window.frame : view.bounds
        let scale: CGFloat = 2
        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: Int(bounds.width * scale),
            pixelsHigh: Int(bounds.height * scale),
            bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
            colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0
        ) else { return nil }
        rep.size = bounds.size

        if let ctx = NSGraphicsContext(bitmapImageRep: rep) {
            NSGraphicsContext.saveGraphicsState()
            NSGraphicsContext.current = ctx
            // A saturated stand-in for the desktop, so transparency is visible — unless
            // the caller is going to composite the panel over a real backdrop itself
            // (`--capture-alpha`), where a stand-in underneath would be a lie.
            if !CommandLine.arguments.contains("--capture-alpha") {
                NSGradient(colors: [
                    NSColor(srgbRed: 0.16, green: 0.10, blue: 0.72, alpha: 1),
                    NSColor(srgbRed: 0.95, green: 0.55, blue: 0.22, alpha: 1),
                ])?.draw(in: NSRect(origin: .zero, size: bounds.size), angle: -35)
            }
            if let image = view.bitmapImageRepForCachingDisplay(in: view.bounds) {
                view.cacheDisplay(in: view.bounds, to: image)
                let repImage = NSImage(size: view.bounds.size)
                repImage.addRepresentation(image)
                repImage.draw(in: NSRect(origin: .zero, size: bounds.size))
            }
            ctx.flushGraphics()
            NSGraphicsContext.restoreGraphicsState()
        }

        return rep.representation(using: .png, properties: [:])
    }

    // MARK: Status item

    /// Quit takes the gateway with it. A helper left behind would hold its port, keep
    /// proxying for agents whose panel is gone, and be invisible in the menu bar — the
    /// exact "secret second service" this merge exists to remove.
    func applicationWillTerminate(_ notification: Notification) {
        // The one switch this app must never leave behind: `disablesleep` outlives a crash, a
        // reboot and the person who flipped it, and a Mac that never sleeps again because a
        // menubar app was closed is not a trade anybody agreed to.
        MainActor.assumeIsolated { StayAwake.shared.stop() }
        gateway.shutdown()
    }


    /// Registers a combination, posts the event Carbon would deliver for it, and reports
    /// whether the panel's trigger ran.
    /// Starts stay-awake the way the switch does, then asks the machine whether it took.
    ///
    /// The switch used to be believed because it set its own flag: `active` was true while the
    /// count read 00:00:00, which said nothing about whether a sleep assertion existed. This
    /// checks the assertion itself.
    private func runAwakeSelfTest() {
        let awake = StayAwake.shared
        awake.start()
        // The assertion is registered by the child a moment after it forks, and the count is
        // published by a timer on this run loop: sleeping the thread here would freeze the very
        // thing being measured. Spinning it is what the panel does while it is open.
        RunLoop.main.run(until: Date().addingTimeInterval(2))
        print("stay awake: active=\(awake.active) problem=\(awake.problem ?? "none") elapsed=\(awake.elapsed)")
        RunLoop.main.run(until: Date().addingTimeInterval(2))
        print("stay awake after two more seconds: elapsed=\(awake.elapsed)")
        let assertions = run("/usr/bin/pmset", ["-g", "assertions"])
        for line in assertions.split(separator: "\n") where line.contains("caffeinate") {
            print("assertion: \(line.trimmingCharacters(in: .whitespaces))")
        }
        print("assertions mention caffeinate: \(assertions.contains("caffeinate"))")
        // The lid half: with the approval in place this is written without a prompt, and it is
        // what makes the switch mean the whole machine rather than the screen.
        print("lid: closed=\(awake.lidClosed) problem=\(awake.problem ?? "none") marker=\(FileManager.default.fileExists(atPath: StayAwake.markerURL.path))")
        for line in run("/usr/bin/pmset", ["-g"]).split(separator: "\n") where line.contains("SleepDisabled") {
            print("pmset: \(line.trimmingCharacters(in: .whitespaces))")
        }
        awake.stop()
        print("stay awake after stop: active=\(awake.active) lid=\(awake.lidClosed) marker=\(FileManager.default.fileExists(atPath: StayAwake.markerURL.path))")
        for line in run("/usr/bin/pmset", ["-g"]).split(separator: "\n") where line.contains("SleepDisabled") {
            print("pmset after stop: \(line.trimmingCharacters(in: .whitespaces))")
        }
        NSApp.terminate(nil)
    }

    private func run(_ tool: String, _ arguments: [String]) -> String {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: tool)
        process.arguments = arguments
        let pipe = Pipe()
        process.standardOutput = pipe
        process.standardError = pipe
        guard (try? process.run()) != nil else { return "" }
        let data = pipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()
        return String(decoding: data, as: UTF8.self)
    }

    private func runShortcutSelfTest() {
        let test = PanelShortcut(
            keyCode: 35, // P
            modifiers: NSEvent.ModifierFlags([.command, .option]).rawValue,
            display: "⌥⌘P"
        )
        var fired = false
        ShortcutStore.shared.onTrigger = { fired = true }
        ShortcutStore.shared.set(test)
        guard let error = ShortcutStore.shared.problem else {
            var event: EventRef?
            CreateEvent(nil, OSType(kEventClassKeyboard), UInt32(kEventHotKeyPressed), 0, 0, &event)
            if let event {
                var id = EventHotKeyID(signature: 0x50535359, id: 1) // "PSSY"
                SetEventParameter(
                    event,
                    EventParamName(kEventParamDirectObject),
                    EventParamType(typeEventHotKeyID),
                    MemoryLayout<EventHotKeyID>.size,
                    &id
                )
                SendEventToEventTarget(event, GetApplicationEventTarget())
            }
            DispatchQueue.main.asyncAfter(deadline: .now() + 2) {
                // stderr, written directly: `terminate` ends the process before a buffered
                // stdout line is flushed, which is a diagnostic that prints nothing.
                FileHandle.standardError.write(Data(("shortcut: " + (fired ? "fired" : "no trigger") + "\n").utf8))
                exit(fired ? 0 : 1)
            }
            return
        }
        FileHandle.standardError.write(Data(("shortcut: " + error + "\n").utf8))
        exit(1)
    }

    private func buildStatusItem() {
        statusItem = NSStatusBar.system.statusItem(withLength: NSStatusItem.variableLength)
        guard let button = statusItem.button else { return }
        button.image = Self.statusImage()
        button.image?.isTemplate = true
        button.imagePosition = .imageOnly
        button.toolTip = "Passy"
        button.action = #selector(statusItemClicked)
        button.target = self
        // A right click opens the app's own menu; without the action mask AppKit only
        // reports the left button and the second gesture does nothing at all.
        button.sendAction(on: [.leftMouseUp, .rightMouseUp])
    }

    /// A tiny bar-chart glyph so the item reads at 18pt. Drawn rather than
    /// shipped as an asset so it stays crisp at any scale.
    private static func statusImage() -> NSImage {
        // The same drawing as the panel's custom-provider row, so the notch and that row
        // are recognisably one mark rather than two things that happen to be bars.
        // 13pt tall is what a menu bar glyph is on this scale; the mark's own height is the
        // drawing's unit, so asking for 13 fills the bar without clipping it.
        let image = PassyMark.image(size: 13)
        image.isTemplate = true
        return image
    }

    // MARK: Popover

    private func buildPopover() {
        popover = NSPopover()
        popover.behavior = .transient
        // Which transitions animate is decided per open, in `toggle(animated:)`: a click keeps
        // the fade, a hot key does not.
        popover.animates = true
        popover.delegate = self

        // A resolution change or an unplugged display can leave an open panel on a screen
        // that no longer exists. The panel is transient, so closing it is the whole fix: the
        // next click re-shows it with the geometry that exists then.
        NotificationCenter.default.addObserver(
            self, selector: #selector(screensMayHaveChanged),
            name: NSApplication.didChangeScreenParametersNotification, object: nil
        )
        // Follow the theme: the bezel is AppKit's, so it has to be told again whenever
        // the panel's appearance changes.
        NotificationCenter.default.addObserver(
            self, selector: #selector(themeMayHaveChanged),
            name: UserDefaults.didChangeNotification, object: nil
        )
        // The bezel is rebuilt by AppKit at moments this app does not choose: on a wake,
        // when the popover is shown again after the system has torn its window down, and on
        // becoming active. A rebuilt bezel is a fresh `.appearanceBased` material with no
        // tint, which reads as a flat black or white sheet in place of the glass, and it
        // happened "after a while" rather than on any one click. Every one of those moments
        // re-applies what the theme asks for.
        for name in [
            NSApplication.didBecomeActiveNotification,
            NSPopover.didShowNotification,
            NSWindow.didBecomeKeyNotification,
        ] {
            NotificationCenter.default.addObserver(
                self, selector: #selector(bezelMayHaveGoneStale),
                name: name, object: nil
            )
        }
        NSWorkspace.shared.notificationCenter.addObserver(
            self, selector: #selector(bezelMayHaveGoneStale),
            name: NSWorkspace.didWakeNotification, object: nil
        )
        // `--capture ... --tab setup` photographs a specific tab. Without this the
        // capture mode always landed on Active, so any other tab could only be
        // checked through the offscreen snapshot — which is not the same render.
        var initialTab = Tab.active
        if let i = CommandLine.arguments.firstIndex(of: "--tab"),
           i + 1 < CommandLine.arguments.count,
           let parsed = Tab(rawValue: CommandLine.arguments[i + 1]) {
            initialTab = parsed
        }
        // `--range 3d|7d|30d` photographs a specific trace window. Without it the
        // capture always showed one day, so a change to the wider ranges could only be
        // checked in a mode that never rendered them.
        var initialRange: TraceRange?
        if let i = CommandLine.arguments.firstIndex(of: "--range"),
           i + 1 < CommandLine.arguments.count,
           let parsed = TraceRange(rawValue: CommandLine.arguments[i + 1]) {
            initialRange = parsed
        }
        let host = NSHostingController(
            rootView: PassyBarView(
                store: store, initialTab: initialTab,
                initialRange: initialRange, gateway: gateway
            )
        )
        // SwiftUI's hosting view defaults to an opaque backing layer. Without
        // this the NSVisualEffectView has nothing to blend with and the panel
        // stays a flat rectangle no matter what the SwiftUI side says.
        host.view.wantsLayer = true
        host.view.layer?.backgroundColor = NSColor.clear.cgColor
        popover.contentViewController = host
    }

    /// Reads the panel's data as soon as the gateway is listening.
    ///
    /// The order matters and is the point: cache, then the live read, then the poll. The
    /// cache is drawn instantly even if the read is slow, and by the time a person clicks the
    /// status item the read has usually finished, so the first frame is the real one.
    ///
    /// A failure here is silent on purpose. The panel still loads itself on open, exactly as
    /// it did before this existed, so a gateway that takes longer than the launch to answer
    /// costs a slow first open rather than an empty one.
    private func warmPanelData() async {
        store.loadCache()
        guard let port = gateway.port else { return }
        await store.attach(
            toGateway: URL(string: "http://127.0.0.1:\(port)")!,
            key: gateway.settings.gatewayKey
        )
        // Before the first open, not on it: a request made while the panel is closed belongs
        // in the panel when it is opened.
        store.startPolling()
    }

    /// Left click opens the panel, right click opens the menu every menubar app owes you.
    @objc private func statusItemClicked() {
        if NSApp.currentEvent?.type == .rightMouseUp {
            showStatusMenu()
        } else if !popover.isShown, CFAbsoluteTimeGetCurrent() - popoverClosedAt < 0.25 {
            return
        } else {
            toggle()
        }
    }

    func popoverWillClose(_ notification: Notification) {
        popoverClosedAt = CFAbsoluteTimeGetCurrent()
    }

    func popoverDidClose(_ notification: Notification) {
        popoverClosedAt = CFAbsoluteTimeGetCurrent()
    }

    /// The status item's right-click menu, drawn by the app.
    private func showStatusMenu() {
        guard let button = statusItem.button else { return }
        statusMenu?.close()
        statusMenu = nil
        gateway.reloadSettings()

        let activeCards = (gateway.settings.cards ?? []).filter { $0.archived != true }
        let entries: [StatusMenuEntry] = [
            .item(
                title: "Copy Gateway URL",
                enabled: gateway.endpointURL() != nil,
                action: { [weak self] in self?.copyGatewayURL() }
            ),
            .submenu(
                title: "Cards",
                items: activeCards.map { card in
                    StatusMenuSubItem(
                        title: card.name,
                        enabled: true,
                        action: { [weak self] in self?.gateway.copyCardToken(card) }
                    )
                }
            ),
            .item(
                title: "Check for Updates...",
                enabled: true,
                action: { [weak self] in self?.checkForUpdates() }
            ),
            .separator,
            .item(
                title: "Close Passy Mi",
                enabled: true,
                action: { [weak self] in self?.closeApp() }
            ),
        ]
        let rawTheme = UserDefaults.standard.string(forKey: "passy.theme")
        let theme = rawTheme.flatMap(Passy.Theme.init(rawValue:)) ?? .dark
        let appearance = NSAppearance(named: theme == .light ? .aqua : .darkAqua)
            ?? NSApp.effectiveAppearance
        let controller = StatusMenuController(entries: entries, appearance: appearance)
        statusMenu = controller
        controller.show(relativeTo: button) { [weak self, weak controller] in
            if self?.statusMenu === controller {
                self?.statusMenu = nil
            }
        }
    }

    @objc private func copyGatewayURL() {
        gateway.copyBaseURL()
    }

    /// The menu's way to Cards: open the panel there when it is closed, and point an already
    /// open panel at it. The notification is posted after the show so the page is built when
    /// the tab change arrives.
    @objc private func openCards() {
        let wasShown = popover.isShown
        if !wasShown { toggle(animated: true) }
        DispatchQueue.main.async {
            NotificationCenter.default.post(name: .passyOpenTab, object: Tab.cards.rawValue)
        }
    }

    @objc private func closeApp() {
        popover.performClose(nil)
        NSApp.terminate(nil)
    }

    /// One check, reported once. The answer arrives in an alert because the menu has already
    /// closed by the time the feed replies; a menu item that silently does nothing is worse
    /// than one that says it could not tell.
    @objc private func checkForUpdates() {
        Task { @MainActor in
            let outcome = await Updates.check()
            let alert = NSAlert()
            alert.alertStyle = .informational
            switch outcome {
            case let .current(version):
                alert.messageText = "Passy \(version) is up to date"
                alert.informativeText = "You are running the newest version."
                alert.runModal()
            case let .available(version, page):
                alert.messageText = "Passy \(version) is available"
                alert.informativeText = "You are running \(Updates.currentVersion)."
                alert.addButton(withTitle: "Get the update")
                alert.addButton(withTitle: "Later")
                if alert.runModal() == .alertFirstButtonReturn {
                    NSWorkspace.shared.open(page)
                }
            case let .unreachable(reason):
                alert.messageText = "Could not check for updates"
                alert.informativeText = reason + " You are running \(Updates.currentVersion)."
                alert.addButton(withTitle: "OK")
                alert.addButton(withTitle: "Open releases")
                if alert.runModal() == .alertSecondButtonReturn {
                    NSWorkspace.shared.open(AppLinks.releases)
                }
            }
        }
    }

    @objc private func toggle() { toggle(animated: true) }

    /// Open or close the panel, fading in or not.
    ///
    /// Opening is where the fade belongs: a click is a deliberate gesture and the panel rising
    /// into place is the polish. Closing never fades, for either gesture: the popover's close
    /// animation measured 525ms, half a second of a window that is on its way out, and that is
    /// most of what made the panel feel slow. A hot key also skips the open fade, because it
    /// gets pressed in bursts and a second press during the fade read as ignored.
    private func toggle(animated: Bool) {
        guard let button = statusItem.button else { return }
        // Read at the moment of the transition, not at construction: one popover serves both.
        if popover.isShown {
            popover.animates = false
            popover.performClose(nil)
        } else {
            popover.animates = animated
            showPanel(under: button, attempt: 0)
        }
    }

    /// Show the panel under its status item, and never let it open half off the screen.
    ///
    /// AppKit places a popover from the anchor's screen geometry, and that geometry can be
    /// stale: a display resolution change, a Space switch, or a status item that was ⌘-dragged
    /// while the panel was closed can all leave the popover positioned for the screen it is
    /// not being shown on. Seen on this Mac as a 412pt panel whose right edge sat 58pt past a
    /// 1512pt display — clipped mid-word, arrow over the menu bar item, nothing apparently
    /// wrong to the code that asked for it.
    ///
    /// So: show, then check the result instead of trusting it. A placement that is off a
    /// display, or not under the item, is closed and shown once more from a settled runloop,
    /// which makes AppKit recompute against the screens that exist now and keeps the notch on
    /// the button. If it is still out, the frame is clamped into the item's visible frame: a
    /// panel whose arrow is slightly off its item beats one missing its right side.
    private func showPanel(under button: NSStatusBarButton, attempt: Int) {
        // Before the show: the popover's window and its bezel are built *during* the show,
        // and a bezel built into one appearance keeps it for as long as the window lives —
        // which is how a dark panel ends up with a white arrow. The call after the show is
        // still needed, because on the first show the bezel does not exist before it.
        applyBezelTint()
        popover.show(relativeTo: button.bounds, of: button, preferredEdge: .minY)
        // `makeKey` is enough to take keyboard focus for the fields. An explicit
        // `NSApp.activate(ignoringOtherApps:)` was here and is an accessory app
        // asserting itself over whatever the user was doing — it can pull focus
        // from the frontmost app on every open, which is not something a menubar
        // utility should ever do unasked.
        //
        // A capture run is the exception: it opens on top of whatever the user is
        // doing and photographs itself, so taking the keyboard would collect their
        // keystrokes into the fields being photographed. That is not a screenshot of
        // the app, it is a screenshot of the user typing into a window they did not
        // ask for. Seen happening twice before this was fixed.
        if captureTo == nil, let window = popover.contentViewController?.view.window {
            window.makeKey()
            // A hot key makes the window key without a click, and AppKit then hands the
            // keyboard to the first field it finds: opening on Settings put the cursor inside
            // the port field and a typed phrase edited a port. The panel's own view takes the
            // focus instead, so nothing is being edited until something is clicked.
            window.makeFirstResponder(window.contentView)
        }
        // The fade is the open only. Left on, it would also animate every dismissal —
        // a click outside, a Space switch — for half a second of window on its way out.
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.35) { [weak self] in
            self?.popover.animates = false
        }
        // AppKit creates the popover's window lazily on first show, so this is the
        // earliest moment the bezel exists to be tinted, and its glass can still arrive a
        // frame or two later.
        bezelMayHaveGoneStale()

        guard let window = popover.contentViewController?.view.window else { return }
        let anchor = button.window.map { $0.convertToScreen(button.convert(button.bounds, to: nil)) }
        if sitsWell(window.frame, under: anchor) { return }
        print("[panel] shown at \(window.frame) under anchor \(String(describing: anchor)); repairing (attempt \(attempt))")

        if attempt == 0 {
            popover.performClose(nil)
            reShow(under: button, attempt: 1)
            return
        }

        // Still out after a clean re-show: place it inside the display the item is on.
        guard let screen = button.window?.screen ?? NSScreen.main else { return }
        let visible = screen.visibleFrame.insetBy(dx: 8, dy: 8)
        var frame = window.frame
        frame.origin.x = min(max(frame.minX, visible.minX), visible.maxX - frame.width)
        frame.origin.y = min(max(frame.minY, visible.minY), visible.maxY - frame.height)
        if frame != window.frame {
            print("[panel] clamped to \(frame)")
            window.setFrame(frame, display: true)
        }
    }

    /// Show again once the close has actually finished.
    ///
    /// `performClose` is animated, so `isShown` is still true on the next runloop tick and a
    /// plain `show` there is dropped — the panel would close and never come back. The retry
    /// waits for the close to land (at most half a second) and then shows.
    private func reShow(under button: NSStatusBarButton, attempt: Int, waited: Int = 0) {
        DispatchQueue.main.asyncAfter(deadline: .now() + 0.05) { [weak self] in
            guard let self else { return }
            if self.popover.isShown {
                guard waited < 10 else { return }
                self.reShow(under: button, attempt: attempt, waited: waited + 1)
                return
            }
            self.showPanel(under: button, attempt: attempt)
        }
    }

    /// Whether a popover frame is on a display and above the item it belongs to.
    ///
    /// Both halves matter: a popover can be fully on screen and still be somewhere the person
    /// did not click (AppKit's answer to an anchor it cannot resolve), and it can be neatly
    /// under its item while hanging off the edge of the display.
    private func sitsWell(_ frame: NSRect, under anchor: NSRect?) -> Bool {
        guard !frame.isEmpty else { return true }
        // Horizontally against the full screen and vertically only at the bottom: a popover
        // attached to the menu bar legitimately reaches up behind the menu bar, so a
        // visibleFrame test would flag every correct placement as broken.
        let onScreen = NSScreen.screens.contains { screen in
            frame.minX >= screen.frame.minX - 1 &&
                frame.maxX <= screen.frame.maxX + 1 &&
                frame.maxY >= screen.frame.minY + 1
        }
        guard onScreen else { return false }
        guard let anchor else { return true }
        return abs(frame.midX - anchor.midX) <= frame.width / 2 + 8
    }


    /// The theme the bezel was last built for. Every change of it rebuilds the window, not
    /// only a change of appearance: dark and glass share the dark appearance, so the old test
    /// let their switch through, and the bezel kept the opaque dark tint it composited with
    /// while the rest of the panel had already gone to glass.
    private var bezelTheme: Passy.Theme?

    /// The theme lives in `UserDefaults` (`passy.theme`), written by the store whenever
    /// the theme button is pressed, so that notification is the app's only signal that
    /// the bezel needs repainting.
    @objc private func screensMayHaveChanged() {
        if popover.isShown { popover.performClose(nil) }
    }

    @objc private func themeMayHaveChanged() {
        applyBezelTint()
    }

    /// Re-applies the bezel and then again a beat later, because AppKit builds the glass
    /// view during the show rather than before it: an apply that only ran once could land
    /// while there is still nothing to tint, and the panel then kept the default material
    /// for the rest of its life.
    @objc private func bezelMayHaveGoneStale() {
        applyBezelTint()
        for delay in [0.15, 0.6] {
            DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak self] in
                self?.applyBezelTint()
            }
        }
        startBezelWatch()
    }

    /// Watches the bezel while the panel is open.
    ///
    /// The list of moments that rebuild AppKit's glass is a list this app cannot finish: a
    /// wake, a display change, a Space switch, a system appearance change, a window this
    /// process never saw being made. Rather than enumerate triggers, the panel checks the
    /// material it is actually drawing twice a second and re-applies when it is not the one
    /// the theme asked for. Cheap: a subview walk over one window, only while it is open.
    private var bezelWatch: Timer?

    private func startBezelWatch() {
        bezelWatch?.invalidate()
        guard popover.isShown else { return }
        bezelWatch = Timer.scheduledTimer(withTimeInterval: 1, repeats: true) { [weak self] _ in
            Task { @MainActor [weak self] in
                guard let self, self.popover.isShown else {
                    self?.bezelWatch?.invalidate()
                    self?.bezelWatch = nil
                    return
                }
                if self.bezelNeedsApplying() { self.applyBezelTint() }
            }
        }
    }

    /// Whether what is on screen differs from what the theme asks for.
    private func bezelNeedsApplying() -> Bool {
        guard let window = popover.contentViewController?.view.window else { return false }
        let raw = UserDefaults.standard.string(forKey: "passy.theme")
        let theme = raw.flatMap(Passy.Theme.init(rawValue:)) ?? .dark
        let tint = PopoverBezel.tint(for: theme)
        var stale = false
        // The window AppKit puts back after a wake takes the system's appearance, not the
        // theme's: on a light Mac that is a pale glass panel in glass mode, one the material
        // alone would not show as wrong.
        let appearance = NSAppearance(named: theme == .light ? .aqua : .darkAqua)
        if window.appearance?.name != appearance?.name { stale = true }
        if popover.appearance?.name != appearance?.name { stale = true }
        walkBezel(window) { view in
            if view.responds(to: Selector(("tintColor"))),
               String(describing: type(of: view)).contains("Glass") {
                let current = view.value(forKey: "tintColor") as? NSColor
                if current != tint { stale = true }
            }
            guard let effect = view as? NSVisualEffectView else { return }
            if theme == .glass,
               effect.material != .popover || effect.blendingMode != .behindWindow || effect.state != .active {
                stale = true
            }
        }
        return stale
    }

    private func walkBezel(_ window: NSWindow, _ body: (NSView) -> Void) {
        guard let root = window.contentView?.superview ?? window.contentView else { return }
        walkBezel(root, body)
    }

    private func walkBezel(_ view: NSView, _ body: (NSView) -> Void) {
        body(view)
        for sub in view.subviews { walkBezel(sub, body) }
    }

    private func applyBezelTint() {
        let raw = UserDefaults.standard.string(forKey: "passy.theme")
        let theme = raw.flatMap(Passy.Theme.init(rawValue:)) ?? .dark
        // The appearance moves with the tint: AppKit draws the bezel's hairline, the
        // focus rings and the fields' native bits, and a light panel framed by dark
        // system chrome is the seam this whole change exists to remove.
        //
        // Glass takes the *dark* appearance: a light frost with a dark wash reads as grey,
        // which is what "glass" looked like before this — a grey sheet with a blurred edge.
        // Frosted dark keeps the wallpaper's own colour saturated through the panel, and a
        // thin wash is then all the white ink needs.
        let appearance = NSAppearance(named: theme == .light ? .aqua : .darkAqua)
        let switched = bezelTheme != nil && bezelTheme != theme
        let wasVisible = popover.contentViewController?.view.window?.isVisible ?? false
        bezelTheme = theme
        popover.appearance = appearance
        // And on the *window*, not only the popover: the bezel and its arrow live in the
        // window's frame view, outside the content this controller owns, so the popover's own
        // appearance does not reach them.
        popover.contentViewController?.view.window?.appearance = appearance
        PopoverBezel.apply(theme: theme, in: popover.contentViewController?.view.window)

        // A bezel that is already on screen keeps the pixels it first composited with: the
        // appearance does arrive (the glass view reports DarkAqua), the tint is set, and the
        // arrow still paints white — a stale layer under a panel that has already restyled
        // itself. Measured, not assumed: 438pt glass view, DarkAqua, tint 0.141/0.145/0.169,
        // white arrow. Nothing short of taking the window down and showing it again repaints
        // it, so a light-to-dark switch reopens the panel, through the same close-and-wait the
        // placement repair uses — a show during the animated close is dropped.
        guard switched, wasVisible else { return }
        popover.performClose(nil)
        if let button = statusItem.button { reShow(under: button, attempt: 0) }
    }

    // Dismissal on outside click is deliberately NOT handled here.
    //
    // `.transient` already closes the popover when the user clicks elsewhere. The
    // `NSEvent.addGlobalMonitorForEvents` that used to live here was redundant with
    // it, and a global monitor is the one construct in a menubar app that can
    // observe every click on the system — if it ever leaks (an abnormal close, a
    // crash between show and close) it keeps receiving events with no popover to
    // close. Not worth the risk for behaviour the framework already provides.
}

extension Notification.Name {
    static let passyRefreshTick = Notification.Name("passy.refresh.tick")
    /// A status-menu shortcut naming the page it should open, e.g. Cards.
    static let passyOpenTab = Notification.Name("passy.open.tab")
    /// Posted after a reset has wiped the install, so the panel can leave whatever page it
    /// was on and open Get started: a reset that left the settings page on screen looked
    /// like a page that had emptied itself rather than a fresh install.
    static let passyDidReset = Notification.Name("passy.did.reset")
}
