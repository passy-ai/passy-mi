import AppKit
import SwiftUI
import UniformTypeIdentifiers

/// Settings: the way into onboarding, the two facts about the server this app *is* — where
/// agents reach it, and whether the model list is readable without a key — and the two
/// things you can do to the data it has collected.
///
/// Ported from `docs/settings.md` and `components/SettingsScreen.tsx`. The order is the
/// argument: where do I point my agents → who can read my model list → am I keeping spans →
/// get my data out → throw it all away → complain → start over. Three placements are
/// deliberate: Reset has its own section (a destructive act never shares a row with a safe
/// one), Feedback is a door drawn as a link, and Get started sits last because it is the one
/// section that is not a setting.
///
/// The appearance switch is not here — it is pinned to the panel's bottom-left corner in the
/// shell, because it is a fact about the window rather than a setting of anything on this
/// page, and it is the only control that does not scroll.
struct SettingsScreen: View {
    @Environment(\.passyTheme) private var theme

    var gateway: GatewayController
    /// The gateway's own client, for the one row that reads the database rather than a file
    /// beside it: the history export.
    var api: PassyClient?
    /// The panel preference for opening pages below their search and filter row.
    var scrollUpForTools: Binding<Bool>
    /// Onboarding, reached from here rather than from an icon in the header.
    var onNewKey: () -> Void
    var onStartSetup: () -> Void

    /// Two facts with nowhere else to live yet. The gateway has no retention knob, and
    /// forwarding is implied by the one endpoint it exports to, so these are the page's own
    /// preferences until the collector grows a settings section of its own.
    /// Retention as the document has it. A copy in UserDefaults outlived the document it
    /// described: the panel showed a week while the gateway kept a day.
    @State private var retainDays = 1
    /// and a partial update would be a second source of truth for what "enabled" means.
    /// The add form is a decision, not a permanent part of the page: two empty fields sat under
    /// the list inviting a mistake.
    @ObservedObject private var awake = StayAwake.shared
    /// Forwarding is a property of the collectors, not a flag of their own.
    private var forwardTraces: Bool {
        gateway.settings.tracing?.forward ?? true
    }

    @State private var portText = ""
    @State private var confirming = false
    @State private var copied = false
    @State private var tracesCopied = false
    @State private var retentionOpen = false
    @State private var loginItemOn = LoginItem.isOn
    @State private var loginItemError: String?
    @FocusState private var portFocused: Bool

    /// The port spans arrive on. Always yours to type: a port that only became editable once a
    /// switch was on was a field with a lock on it and a setting to explain the lock.

    private var port: Int? { Int(portText).flatMap { (1025...65535).contains($0) ? $0 : nil } }

    /// Whether `localhost` on this port reaches something that is not the gateway. macOS
    /// resolves the name to ::1 first, where a second server can hold the same port, and the
    /// endpoint above is only reachable because it is the literal dotted quad. Saying so is
    /// cheaper than letting a request come back 401 from a service the user never installed.
    @State private var localhostTaken = false
    /// The recorded combination, read once so the row draws without starting the hot key.
    @State private var shortcutStored = ShortcutStore.read()
    @State private var recording = false
    @State private var shortcutMonitor: Any?


    /// The string you paste. A whole URL, scheme and all: an agent handed
    /// `localhost:3202/v1` has to be told what protocol to speak, and the copy button is the
    /// one place that can say it for them.
    /// Shown without the scheme, copied with it: `http://` is noise in a field you read and
    /// mandatory in a URL you paste.
    /// The port the gateway is actually listening on, which is not always the one asked for:
    /// a port that is taken makes the gateway fall back to a free one rather than refuse to
    /// start, and the address this page prints has to be the address that answers.
    private var boundPort: Int { gateway.port ?? gateway.settings.port }

    /// Set when the panel asked for one port and the gateway came up on another. The
    /// document keeps the request, so the fix is to free the port and retry rather than to
    /// write the fallback down as if it had been chosen.
    private var portFellBack: Bool {
        guard let bound = gateway.port, bound > 0 else { return false }
        return bound != gateway.settings.port
    }

    /// The host printed above. `localhost` is what a person types and pastes, and the gateway
    /// binds `[::1]` so the name reaches it; the dotted quad is used only when the probe below
    /// found that address already held by something else on this port.
    private var endpointHost: String {
        localhostTaken ? GatewayController.fallbackHost : GatewayController.host
    }

    private var endpoint: String { "\(endpointHost):\(boundPort)/v1" }
    private var endpointCopied: String { "http://\(endpoint)" }

    /// The span URL, the same way: whole, and on whichever port it is being served.
    private var tracesEndpoint: String { "\(endpointHost):\(boundPort)/v1/traces" }
    private var tracesEndpointCopied: String { "http://\(tracesEndpoint)" }

    /// On when the document does not say, which is the fresh-install answer: the gateway
    /// collects traces on this machine until someone turns it off. Reading the absent key as
    /// off made the section open switched off on a new install.
    private var tracingEnabled: Bool { gateway.settings.tracing?.enabled ?? true }

    /// How many collectors a span would be forwarded to. One today: the single endpoint the
    /// tracing section configures, and only while forwarding is on.
    private var endpointCount: Int {
        let endpoint = gateway.settings.tracing?.endpoint ?? ""
        return forwardTraces && !endpoint.isEmpty ? 1 : 0
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            // The shortcut opens the page, because it is the one setting about getting here.
            shortcutSection
                .id(PageScrollAnchor.content(for: .gateway))
            // A setting about starting belongs above the address it starts, not under Export:
            // the two decide how the gateway runs, the address is where it listens.
            startupSection
            stayAwakeSection
            endpointSection
            // Raised while its retention menu is down: the cards under it paint later in the
            // page, and a menu is drawn inside the page rather than in a popover.
            tracesSection.raisesOpenChipMenu()
            exportSection
            resetSection
            // The flow, while it is a development surface. It sits above App because it is
            // about using the app; everything under App is about the app itself.
            #if DEV_BUILD
            getStartedSection
            #endif
            appSection
            // Pages sits beside App, near the foot: it is about how the panel reads rather
            // than how the gateway runs, and it belongs after the sections that set up data.
            pagesSection
            // Feedback closes the page: it is about what is missing from all of it, so it
            // reads last, after the sections it might be about.
            feedbackSection
        }
        .scrollTargetLayout()
        .onAppear {
            portText = String(gateway.settings.port)
            retainDays = gateway.settings.tracing?.retentionDays ?? 1
        }

        .onChange(of: gateway.settings.tracing?.retentionDays) { _, next in
            retainDays = next ?? 1
        }
        // Follows a port that changed elsewhere (a fresh document, a bind that fell back).
        .onChange(of: gateway.settings.port) { _, next in
            if port == nil || !portFocused { portText = String(next) }
        }
        // The field is the only place the number is typed, so it is also the only place it
        // can be wrong: digits only, five at most, and the change is applied once the number
        // is actually a port — which is what makes typing "3210" over "3201" one restart
        // rather than three.
        .onChange(of: portText) { _, next in
            let digits = next.filter(\.isNumber).prefix(5)
            if String(digits) != next { portText = String(digits) }
        }
        .task(id: gateway.settings.port) {
            // The port the gateway actually holds, not the field: while a number is being
            // typed the row is not the address anything is listening on yet.
            await probeLocalhost()
        }
        .task(id: portText) {
            // Never save the port the gateway happens to be on. When the asked-for port was
            // busy the gateway fell back to another one, and that fallback was written back
            // here as if it had been typed: every agent pointed at the old address, and the
            // panel looked like it had moved them. The document keeps the port a person
            // asked for; the warning above says where the gateway actually is.
            guard let port, port != gateway.settings.port, port != gateway.port else { return }
            try? await Task.sleep(for: .milliseconds(700))
            guard !Task.isCancelled else { return }
            await gateway.setPort(port)
        }
    }

    // MARK: Shortcut

    /// The system-wide combination that opens this panel, recorded here rather than typed as
    /// a menu path: a shortcut anyone can describe but nobody can find is not a feature.
    ///
    /// The chip sits beside the label, not on a row under it. "Open panel" was a whole row
    /// whose only content was a name for the thing the section is already named after, and
    /// the value it showed is an accessory of that label, the way the cup is to Stay awake.
    private var shortcutSection: some View {
        PageSection(
            label: "Keyboard shortcut",
            sentence: "Opens this panel from anywhere."
        ) {
            VStack(alignment: .leading, spacing: 10) {
                // The hints come first so the control is the section's last row: the same
                // place the caffeine button sits, the same place Export sits. A chip alone on
                // the label's line read as a value being reported rather than a thing to press.
                if recording {
                    Text("A combination with ⌘, ⌥ or ⌃, then a key. Esc cancels.")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                }

                if let problem = ShortcutStore.shared.problem, !recording {
                    Text(problem)
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.amber(theme))
                        .fixedSize(horizontal: false, vertical: true)
                }

                HStack(spacing: 12) {
                    Spacer(minLength: 0)
                    shortcutChip
                }
            }
        }
        .onDisappear { stopRecording() }
    }

    /// The combination, or what to press to record one. One control in both states, so
    /// pressing it is the same target whether or not a shortcut is set.
    private var shortcutChip: some View {
        Button {
            recording ? stopRecording() : startRecording()
        } label: {
            HStack(spacing: 6) {
                if recording {
                    PageGlyph(symbol: "dot.radiowaves.left.and.right", size: 11, weight: .medium)
                    Text("Press keys")
                        .font(.system(size: 11.5))
                } else if let shortcut = shortcutStored {
                    // The combination prints its own modifiers: a command glyph in front of
                    // ⌥⌘P said the command key twice.
                    Text(shortcut.display)
                        .font(.system(size: 11.5, weight: .semibold))
                } else {
                    PageGlyph(symbol: "command", size: 11, weight: .medium)
                    Text("Record")
                        .font(.system(size: 11.5))
                }
            }
            .foregroundStyle(PageStyle.ink(theme))
            .padding(.horizontal, 9)
            .frame(height: 22)
            .background(
                recording ? PageStyle.fillStrong(theme) : PageStyle.fill(theme),
                in: RoundedRectangle(cornerRadius: 9, style: .continuous)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 9, style: .continuous)
                    .strokeBorder(
                        recording ? PageStyle.ink(theme).opacity(0.35) : PageStyle.rule(theme),
                        lineWidth: 1
                    )
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help(recording ? "Press the key combination now, or Esc to cancel" : "Change the shortcut")
    }

    private func startRecording() {
        stopRecording()
        recording = true
        // Local, because the panel is key while the person is recording: a global monitor
        // would need the Accessibility permission to do the same job.
        shortcutMonitor = NSEvent.addLocalMonitorForEvents(matching: .keyDown) { event in
            if event.keyCode == 53 { // Esc
                stopRecording()
                return nil
            }
            let flags = event.modifierFlags.intersection([.command, .option, .control, .shift])
            // A bare key would be taken from every app on the Mac, so it is not a shortcut.
            guard !flags.isEmpty else { return nil }
            let shortcut = PanelShortcut(
                keyCode: event.keyCode,
                modifiers: flags.rawValue,
                display: PanelShortcut.display(for: event)
            )
            ShortcutStore.shared.set(shortcut)
            shortcutStored = shortcut
            stopRecording()
            return nil
        }
    }

    private func stopRecording() {
        recording = false
        if let shortcutMonitor {
            NSEvent.removeMonitor(shortcutMonitor)
            self.shortcutMonitor = nil
        }
    }

    // MARK: Endpoint

    /// Asks the IPv6 loopback address who it is. The gateway answers its own `/health` there
    /// once it can bind ::1, so anything else on that address and port is somebody else's
    /// service wearing the name the user is most likely to type.
    private func probeLocalhost() async {
        guard let port = gateway.settings.port as Int?, port > 0,
              let url = URL(string: "http://[::1]:\(port)/health") else {
            localhostTaken = false
            return
        }
        var request = URLRequest(url: url)
        request.timeoutInterval = 1.5
        guard let (data, response) = try? await URLSession.shared.data(for: request) else {
            localhostTaken = false
            return
        }
        let status = (response as? HTTPURLResponse)?.statusCode ?? 0
        let body = String(decoding: data, as: UTF8.self)
        localhostTaken = !(status == 200 && body.contains("passy-bar-gateway"))
    }

    private var endpointSection: some View {
        PageSection(
            label: "Endpoint",
            sentence: "Point your agents at this base URL and they route through Passy Mi."
        ) {
            VStack(alignment: .leading, spacing: 4) {
                EndpointRow(
                    port: $portText,
                    host: endpointHost,
                    copied: copied,
                    onCopy: copyEndpoint
                )

                if let error = gateway.error {
                    Text(error)
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.danger)
                        .fixedSize(horizontal: false, vertical: true)
                }

                if portFellBack, let bound = gateway.port {
                    HStack(alignment: .top, spacing: 8) {
                        Text(gateway.isExternal
                            ? "A gateway started outside this app is on \(bound). The address above is the one that answers; quit it to use \(gateway.settings.port)."
                            : "Port \(gateway.settings.port) is taken. The gateway is on \(bound); the address above is the one that answers.")
                            .font(.system(size: 10))
                            .foregroundStyle(PageStyle.amber(theme))
                            .fixedSize(horizontal: false, vertical: true)

                        Spacer(minLength: 0)

                        if !gateway.isExternal {
                            PageButton(title: "Retry", symbol: "arrow.clockwise", weight: .ghost) {
                                Task { await gateway.retryPort() }
                            }
                            .fixedSize()
                        }
                    }
                }

                if localhostTaken {
                    // The address above has already switched to the dotted quad, so this only
                    // has to say why -- and that the name would reach the other server, which
                    // is the failure the switch prevents.
                    Text("Another server already holds localhost on this port, so the address above uses 127.0.0.1. Paste that one.")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.amber(theme))
                        .fixedSize(horizontal: false, vertical: true)
                }

                // The one thing about the address that is also a setting. It sat in a section
                // of its own called Access, which read as a second subject when it is a
                // property of this endpoint: whether its model list answers without a key.
                HStack(spacing: 12) {
                    Text("Public ")
                        .font(.system(size: 10.5))
                        .foregroundStyle(PageStyle.muted(theme))
                        + Text("/v1/models")
                        .font(.system(size: 10.5))
                        .monospacedDigit()
                        .foregroundStyle(PageStyle.muted(theme))

                    Spacer(minLength: 0)

                    PageSwitch(on: gateway.settings.servesModels) { on in
                        Task { await gateway.setServeModels(on) }
                    }
                    .help("List models without a key")
                }
                .padding(.top, 4)
            }
        }
    }

    /// Copies the whole URL, scheme included, and refuses while there is no port to put in
    /// it: `http://localhost:/v1` is not a URL an agent can use, so copying it would be a lie
    /// with a green tick.
    private func copyEndpoint() {
        guard port != nil else { return }
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        pasteboard.setString(endpointCopied, forType: .string)
        copied = true
        Task {
            try? await Task.sleep(nanoseconds: 1_400_000_000)
            copied = false
        }
    }

    // MARK: Traces server

    private var tracesSection: some View {
        PageSection(
            label: "Traces server",
            // The switch is about collecting at all. It used to write the local span log
            // either way, so "off" only meant "forwarded nowhere" while the panel kept a
            // record of every prompt — which is not what the word means.
            sentence: tracingEnabled
                ? (forwardTraces
                    ? "Traces are collected on this machine and forwarded to your endpoints."
                    : "Traces are collected on this machine; nothing is forwarded.")
                : "Nothing is collected. Turn this on to keep traces on this machine."
        ) {
            VStack(alignment: .leading, spacing: 0) {
                HStack(spacing: 12) {
                    Text("Collect traces here")
                        .font(.system(size: 10.5))
                        .foregroundStyle(PageStyle.muted(theme))

                    Spacer(minLength: 0)

                    PageSwitch(on: tracingEnabled) { on in
                        Task { await gateway.setTracing(enabled: on) }
                    }
                    .help("Collect traces on this machine")
                }

                // The rest only exists while it is on: a retention for a server that is not
                // running is a setting with nothing behind it.
                if tracingEnabled {
                    spanURL
                        .padding(.top, 10)

                    retention
                        .liftsOpenChipMenu()
                        .padding(.top, 12)


                    HStack(alignment: .top, spacing: 12) {
                        VStack(alignment: .leading, spacing: 2) {
                            Text("Forward to endpoints")
                                .font(.system(size: 10.5))
                                .foregroundStyle(PageStyle.muted(theme))
                            Text(forwardLine)
                                .font(.system(size: 10.5))
                                .lineSpacing(2.5)
                                .foregroundStyle(PageStyle.muted(theme))
                                .fixedSize(horizontal: false, vertical: true)
                        }

                        Spacer(minLength: 0)

                        // A switch, like the one that turns tracing on above it: the row read
                        // "On" as a fact about itself, which is a state you cannot change
                        // from the place you are reading it.
                        PageSwitch(on: forwardTraces) { on in
                            Task { await gateway.setForwarding(on) }
                        }
                        .help("Forward traces to your endpoints")
                    }
                    .padding(.top, 10)
                }

                // Outside the switch on purpose: traces collected before it was turned off
                // are still worth exporting, and an export that vanishes with the collector
                // reads as losing the history with it.
                exportHistory
                    .padding(.top, 12)
            }
        }
    }

    /// Traces and the spend they belong to, in one file.
    ///
    /// A profile export is not a history export: the profile is what this install is
    /// configured to do, and the history is what it actually did. Asking for a copy of the
    /// prompts it traced should not also hand over a file of settings, and the button for it
    /// belongs in the section about traces rather than in a general "export data".
    private var exportHistory: some View {
        HStack(alignment: .top, spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text("Export history")
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))
                Text(historyLineText)
                    .font(.system(size: 10.5))
                    .lineSpacing(2.5)
                    .foregroundStyle(PageStyle.muted(theme))
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 0)

            PageButton(title: "Export", symbol: "arrow.down.to.line") {
                exportHistoryFile()
            }
        }
    }

    /// What the export contains. It used to count lines in a file the database replaced, and
    /// to read that count asynchronously, so the row said "nothing kept yet" until a load
    /// finished — including every frame of a capture. The gateway writes the file, so the row
    /// does not need a number to know what it does.
    private var historyLineText: String { "Your requests and traces, in one file." }

    /// The span log and the usage ledger as one document, each line parsed so the file opens
    /// in a viewer instead of needing a line-by-line reader.
    private func exportHistoryFile() {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "passy-history.json"
        panel.allowedContentTypes = [.json]
        panel.canCreateDirectories = true
        guard panel.runModal() == .OK, let url = panel.url else { return }

        guard let api = exportClient else { return }
        Task { @MainActor in
            guard let data = try? await api.historyExport() else { return }
            try? data.write(to: url, options: .atomic)
        }
    }

    /// The gateway's address, for the export: the document's port, since the row can be
    /// drawn before the panel has learned which port its gateway took.
    private var exportClient: PassyClient? {
        let key = gateway.settings.gatewayKey
        guard !key.isEmpty,
              let base = URL(string: "http://127.0.0.1:\(gateway.port ?? gateway.settings.port)")
        else { return nil }
        return PassyClient(baseURL: base, apiKey: key)
    }

    /// The span URL is the request URL's host and port, one path deeper.
    ///
    /// One port, not two: the gateway writes the spans it collects and serves the URL they are
    /// handed to, so a second number for the same process is a number that can disagree with
    /// the one above it. It was 4318 here and 3202 above, and the field invited the reader to
    /// set them differently.
    private var spanURL: some View {
        EndpointRow(
            value: String(gateway.settings.port),
            host: endpointHost,
            copied: tracesCopied,
            help: "Copy traces URL",
            path: "/v1/traces"
        ) {
            copyTraces()
        }
    }

    /// How long the gateway keeps its own copy of the spans.
    ///
    /// The log used to be bounded by count alone, which on a quiet machine meant months and on
    /// a busy one meant a week, with no way to say which. The window is the person's choice and
    /// the gateway applies it to the file it already has, so shortening it takes effect on the
    /// next boot rather than only on the next trace.
    private var retention: some View {
        // One row, like the switches above and below it: the sentence on the left, the
        // control at the end of the line. A full-width select under a label read as a form
        // field, and a form field that wide in a 438-point panel is a lot of empty well for
        // two words.
        HStack(alignment: .top, spacing: 12) {
            VStack(alignment: .leading, spacing: 2) {
                Text("Keep traces for")
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))
                Text(retentionLine)
                    .font(.system(size: 10.5))
                    .lineSpacing(2.5)
                    .foregroundStyle(PageStyle.muted(theme))
                    .fixedSize(horizontal: false, vertical: true)
            }

            Spacer(minLength: 0)

            PageSelectField(
                value: retentionLabel,
                options: Self.retentionLabels,
                compact: true
            ) { label in
                retainDays = Self.retentionDays(for: label)
                Task { await gateway.setTracing(retentionDays: Self.retentionDays(for: label)) }
            }
            .fixedSize()
        }
    }

    /// A day, a week, thirty, ninety, a year, or everything. The short ones are the windows
    /// a person actually asks for, and a day is the default: enough to debug the request that
    /// just failed, short enough that nobody accumulates a month of their own prompts.
    static let retentionLabels = ["1 day", "7 days", "30 days", "90 days", "1 year", "All time"]

    static func retentionDays(for label: String) -> Int {
        switch label {
        case "1 day": 1
        case "7 days": 7
        case "30 days": 30
        case "90 days": 90
        case "1 year": 365
        default: 0
        }
    }

    private var retentionLabel: String {
        let days = gateway.settings.tracing?.retentionDays ?? 0
        switch days {
        case 0: return "All time"
        case 1: return "1 day"
        case 2...7: return "7 days"
        case 8...30: return "30 days"
        case 31...90: return "90 days"
        default: return "1 year"
        }
    }

    private var retentionLine: String {
        let days = gateway.settings.tracing?.retentionDays ?? 0
        guard days > 0 else { return "Nothing is deleted for age." }
        switch days {
        case 365: return "Traces older than a year are deleted."
        case 1: return "Traces older than a day are deleted."
        default: return "Traces older than \(days) days are deleted."
        }
    }

    private func copyTraces() {
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        pasteboard.setString(tracesEndpointCopied, forType: .string)
        tracesCopied = true
        Task {
            try? await Task.sleep(nanoseconds: 1_400_000_000)
            tracesCopied = false
        }
    }

    /// The destination wording names which of the three states you have — off, on and
    /// forwarding, or on and keeping only — because the two switches are not exclusive.
    /// What the switch does, in one line. It used to count the endpoints, which asked the
    /// reader to work out whether one was the right number, and answered a question the
    /// Traces shelf already answers by listing them.
    private var forwardLine: String {
        guard forwardTraces else { return "Traces stay on this Mac." }
        guard endpointCount > 0 else { return "Add an endpoint under Traces to send them anywhere." }
        return "Spans are also sent to your trace endpoints."
    }

    // MARK: Export

    /// The coffee switch: this Mac stays awake while an agent is running.
    ///
    /// The shell function this replaces installed a `stayawake` command into `~/.zshrc` with a
    /// timer in the terminal. Two things were wrong with that as a product: it edited a file
    /// the app does not own, and it held a root setting (`pmset -a disablesleep 1`) that
    /// survives a crash, a reboot and forgetting. This holds the same two switches with the
    /// app's own lifetime: `caffeinate` for idle sleep, and the privileged lid setting written
    /// back to zero when the switch goes off or the app quits.
    private var stayAwakeSection: some View {
        PageSection(
            label: "Keep this Mac awake",
            sentence: awake.active
                ? (awake.lidClosed
                    ? "The Mac will not sleep, closed lid included."
                    : "The Mac will not sleep while this is on.")
                : (awake.hasRule
                    ? "A long run stops when the Mac sleeps. This holds it off while you work."
                    : "A long run stops when the Mac sleeps. A closed lid needs one approval.")
        ) {
            VStack(alignment: .leading, spacing: 10) {
                HStack(spacing: 12) {
                    Spacer(minLength: 0)

                    // The cup and the count are both in the button, the way Export carries its
                    // arrow: one control, and the thing you watch while it runs is inside the
                    // thing you press to stop it.
                    PageButton(
                        title: awake.active ? "Stop \(awake.elapsed)" : "Stay awake",
                        symbol: awake.active ? "cup.and.saucer.fill" : "cup.and.saucer"
                    ) {
                        awake.toggle(!awake.active)
                    }
                }

                if awake.active {
                    // The sub-option only exists while the Mac is being held awake: it is a
                    // stronger version of the same promise, and the password only makes sense
                    // after the cheaper half is already on.
                    HStack(spacing: 8) {
                        Text("Also with the lid closed")
                            .font(.system(size: 10.5))
                            .foregroundStyle(PageStyle.muted(theme))

                        Spacer(minLength: 0)

                        PageSwitch(on: awake.lidClosed) { on in
                            awake.setLidClosed(on)
                        }
                        .help("Hold off lid-close sleep too, which needs your password")
                    }

                    // The price of this switch, said before it is pressed. It is the only
                    // thing in the app that asks for the administrator password, and finding
                    // that out by pressing a toggle is how a switch earns a reputation for
                    // being broken.
                    Text(awake.lidClosed
                         ? "On. Turning this off restores normal sleep, and asks for approval again."
                         : awake.hasRule
                            ? "Closing the lid sleeps the Mac. Turning this on is instant, the approval was set up once."
                            : "Closing the lid sleeps the Mac. Turning this on asks once, then it is instant.")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                        .fixedSize(horizontal: false, vertical: true)
                }

                if let problem = awake.problem {
                    Text(problem)
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                        .fixedSize(horizontal: false, vertical: true)
                }
            }
        }
    }

    private var exportSection: some View {
        PageSection(
            label: "Export profile",
            sentence: "Writes your connections, cards and limits to a JSON file you can keep."
        ) {
            HStack {
                Spacer(minLength: 0)
                PageButton(title: "Export profile", symbol: "arrow.down.to.line") {
                    exportData()
                }
            }
        }
    }

    /// A file the user chooses, written once. The prototype's browser blob is exactly what
    /// this app must not do: on a Mac the save panel is the download.
    private func exportData() {
        let panel = NSSavePanel()
        panel.nameFieldStringValue = "passy-data.json"
        panel.allowedContentTypes = [.json]
        panel.canCreateDirectories = true
        guard panel.runModal() == .OK, let url = panel.url else { return }

        let file = ExportFile(
            exportedAt: ISO8601DateFormatter().string(from: Date()),
            endpoint: endpoint,
            publicModels: gateway.settings.servesModels,
            // Both shelves, including archived cards: an archive exists to be kept, so a
            // backup that dropped it would lose the one thing it promised to hold.
            connections: gateway.settings.providers ?? [],
            cards: gateway.settings.cards ?? [],
            limits: gateway.settings.limits ?? [],
            tracing: gateway.settings.tracing,
            tracesServer: .init(
                enabled: tracingEnabled,
                retainDays: retainDays == 0 ? nil : retainDays,
                forward: forwardTraces
            )
        )

        let encoder = JSONEncoder()
        encoder.outputFormatting = [.prettyPrinted, .sortedKeys]
        encoder.dateEncodingStrategy = .iso8601
        guard let data = try? encoder.encode(file) else { return }
        try? data.write(to: url, options: .atomic)
    }

    // MARK: Reset

    private var resetSection: some View {
        PageSection(
            label: "Reset",
            sentence: confirming
                // The confirming sentence is the last chance to take a copy, which is why
                // Export sits directly above Reset in the order.
                ? "This deletes every connection, card, key and collected trace, and starts the app at Get started. Export first if you want a copy."
                : "Deletes everything and starts again at Get started."
        ) {
            HStack(spacing: 6) {
                Spacer(minLength: 0)

                if confirming {
                    PageButton(title: "Cancel", weight: .ghost) {
                        confirming = false
                    }
                    PageButton(title: "Reset everything", weight: .danger) {
                        reset()
                    }
                } else {
                    // Muted at rest and red only under the pointer: a destructive control
                    // that is always red is a control people press by accident.
                    PageButton(title: "Reset data", symbol: "arrow.counterclockwise", weight: .dangerGhost) {
                        confirming = true
                    }
                }
            }
        }
    }

    private func reset() {
        confirming = false
        // Whatever the fresh document defaults to, not this session's leftovers.
        retainDays = 1
        Task { await gateway.resetData() }
    }

    // MARK: Startup

    /// One switch, no explanation beyond the sentence: the system owns this item, and every
    /// further control here would be a second, stale copy of System Settings.
    private var startupSection: some View {
        PageSection(
            label: "Startup",
            sentence: loginItemOn
                ? (LoginItem.requiresApproval
                    ? "Waiting for approval in System Settings, Login Items."
                    : "Passy Mi opens when you log in.")
                : "Passy Mi does not open when you log in."
        ) {
            HStack(spacing: 12) {
                Text("Launch at login")
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))

                Spacer(minLength: 0)

                PageSwitch(on: loginItemOn) { on in
                    loginItemError = LoginItem.set(on)
                    // Read back rather than trusting the press: the system can refuse, and
                    // approval is a state of its own.
                    loginItemOn = LoginItem.isOn
                }
                .help("Open Passy Mi when you log in")
            }
            .onAppear { loginItemOn = LoginItem.isOn }

            if let loginItemError {
                Text(loginItemError)
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.danger)
                    .fixedSize(horizontal: false, vertical: true)
            }

            if !LoginItem.isInstalled {
                Text("This copy is in a build folder, which the next build replaces. Move it to Applications and it will open at login from there.")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.amber(theme))
                    .fixedSize(horizontal: false, vertical: true)
            }
        }
    }

    // MARK: Feedback

    private var feedbackSection: some View {
        PageSection(
            label: "Feedback",
            sentence: "Found a bug, or want something to work differently? Open an issue on GitHub."
        ) {
            HStack(spacing: 0) {
                Spacer(minLength: 0)
                // No outgoing arrow: the sentence above it already says "on GitHub", and an
                // arrow beside a word that is already a verb is decoration on a button.
                PageButton(
                    title: "Feedback",
                    symbol: "bubble.left"
                ) {
                    if let url = URL(string: "https://github.com/passy-ai/passy-mi") {
                        NSWorkspace.shared.open(url)
                    }
                }
            }
        }
    }

    // MARK: App

    /// The same two commands the status item's right click offers, in the place someone
    /// looks for them: one of them answers a question about this build, the other ends it.
    /// A control that only exists in a menu is a control half the people never find.
    private var appSection: some View {
        PageSection(
            label: "App",
            sentence: "You are running Passy Mi \(Updates.currentVersion)."
        ) {
            VStack(alignment: .leading, spacing: 6) {
                if let update {
                    Text(update)
                        .font(.system(size: 10.5))
                        .foregroundStyle(PageStyle.muted(theme))
                        .frame(maxWidth: .infinity, alignment: .leading)
                }

                HStack(spacing: 6) {
                    // The build's own page, where the version above can be checked against
                    // what is published: the one link this app owes a person.
                    PageMiniButton(symbol: "github", help: "Open the GitHub page") {
                        NSWorkspace.shared.open(AppLinks.repository)
                    }
                    Spacer(minLength: 0)
                    // Quit is on the panel's floor, beside the appearance switch, not here:
                    // it is not a setting, and a power glyph among this card's controls read
                    // as one of them.
                    PageButton(
                        title: checking ? "Checking" : "Check for updates",
                        symbol: "arrow.triangle.2.circlepath",
                        weight: .filled
                    ) {
                        Task { await runUpdateCheck() }
                    }
                    .allowsHitTesting(!checking)
                }
            }
        }
    }

    /// What the last check said, or nil before the first one. Kept after the answer arrives:
    /// a line that appears and then vanishes leaves nobody any better informed.
    @State private var update: String?
    @State private var checking = false

    private func runUpdateCheck() async {
        checking = true
        let outcome = await Updates.check()
        checking = false
        switch outcome {
        case let .current(version):
            update = "Passy \(version) is up to date."
        case let .available(version, _):
            update = "Passy \(version) is available. You are running \(Updates.currentVersion)."
            NSWorkspace.shared.open(AppLinks.releases)
        case let .unreachable(reason):
            update = reason
        }
    }

    // MARK: Pages

    /// Open each page below its search and filter row. The row is still there, above the
    /// content, so scrolling up reaches it; it is not a second toolbar and nothing is hidden.
    private var pagesSection: some View {
        PageSection(
            label: "Pages",
            sentence: "Open at the content. Scroll up to reveal search and filters."
        ) {
            HStack(spacing: 12) {
                Text("Start below tools")
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))

                Spacer(minLength: 0)

                PageSwitch(on: scrollUpForTools.wrappedValue) { on in
                    scrollUpForTools.wrappedValue = on
                }
                .help("Open pages below the search and filter row; scroll up to show it")
            }
        }
    }

    // MARK: Get started

    /// Development only, so the whole section is compiled out of a release build rather than
    /// hidden at runtime: "Start onboarding" is a way back into a flow the release does not
    /// offer, and a card that draws it and then refuses to would be worse than no card.
    #if DEV_BUILD
    private var getStartedSection: some View {
        PageSection(
            label: "Get started",
            sentence: "Connect your providers and subscriptions, then make the key your agents use."
        ) {
            HStack(spacing: 6) {
                Spacer(minLength: 0)
                // The shortcut for someone whose providers are already connected, against the
                // complete path beside it. The asymmetry is the point.
                PageButton(title: "New key", symbol: "key", weight: .ghost, action: onNewKey)
                PageButton(title: "Start onboarding", symbol: "wand.and.stars", action: onStartSetup)
            }
        }
    }
    #endif
}

// MARK: - Export file

/// Everything this app holds, as one file you can keep or move.
private struct ExportFile: Encodable {
    var exportedAt: String
    var endpoint: String
    var publicModels: Bool
    var connections: [GatewaySettings.Provider]
    var cards: [GatewaySettings.Card]
    var limits: [GatewaySettings.Limit]
    var tracing: GatewaySettings.Tracing?
    var tracesServer: TracesServer

    struct TracesServer: Encodable {
        var enabled: Bool
        /// Absent means keep until deleted, which is what the chip's "Forever" says.
        var retainDays: Int?
        var forward: Bool
    }
}
