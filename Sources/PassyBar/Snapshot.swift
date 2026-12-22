import SwiftUI
import AppKit

/// Headless snapshot mode.
///
/// `PassyBar --snapshot <out.png> [--tab active|models|tracing|setup] [--width N]`
/// `[--range 1d|3d|7d|15d|30d] [--theme dark|glass|light] [--wallpaper] [--trace <id|\*>]
/// `[--providers] [--picked a,b] [--open <provider>] [--toggle <modelId>] [--live]`
///
/// This exists so the popover can be verified in CI (and by an agent) without a
/// human clicking a menubar item: it renders the real view tree with real data
/// and writes a PNG. Same code path as the live app — only the host is different.
enum Snapshot {

    /// The flow's write, without the flow's window.
    @MainActor
    enum Shell {
        /// Writes the export file through the same call the button makes.
        @MainActor
        static func exportHistory(to path: String) {
            let controller = GatewayController()
            controller.reloadSettings()
            let port = controller.port ?? controller.settings.port
            guard let base = URL(string: "http://127.0.0.1:\(port)") else {
                print("no gateway address")
                return
            }
            let api = PassyClient(baseURL: base, apiKey: controller.settings.gatewayKey)
            Task { @MainActor in
                do {
                    let data = try await api.historyExport()
                    try data.write(to: URL(fileURLWithPath: path), options: .atomic)
                    let counts = (try? await api.historyCount()) ?? nil
                    print("wrote \(data.count) bytes, requests=\(counts?.requests ?? -1) traces=\(counts?.traces ?? -1)")
                } catch {
                    print("export failed: \(error)")
                }
                controller.shutdown()
                exit(0)
            }
            RunLoop.main.run()
        }

        /// Turns collecting on or off through the same call the switch makes, then reports
        /// the document and what the restarted gateway says.
        @MainActor
        static func setTracing(_ on: Bool) {
            let controller = GatewayController()
            controller.reloadSettings()
            Task { @MainActor in
                await controller.setTracing(enabled: on)
                controller.reloadSettings()
                print("document tracing.enabled=\(controller.settings.tracing?.enabled ?? false)")
                print("retention=\(controller.settings.tracing?.retentionDays ?? -1)")
                print("sinks=\(controller.settings.tracing?.sinks?.count ?? 0)")
                controller.shutdown()
                exit(0)
            }
            RunLoop.main.run()
        }

        /// Rewrites the document through the same encode the panel uses and reports what
        /// each connection still says about itself.
        @MainActor
        static func touchSettings() {
            let controller = GatewayController()
            controller.reloadSettings()
            Task { @MainActor in
                await controller.setServeModels(false)
                await controller.setServeModels(true)
                controller.reloadSettings()
                for provider in controller.settings.providers ?? [] {
                    print("\(provider.name): auth=\(provider.auth ?? "nil") login=\(provider.login ?? "nil") account=\(provider.account ?? "nil")")
                }
                controller.shutdown()
                exit(0)
            }
            RunLoop.main.run()
        }

        /// Changes the port and reports where the gateway ended up.
        @MainActor
        static func setPort(_ port: Int) {
            let controller = GatewayController()
            controller.reloadSettings()
            print("document port: \(controller.settings.port)")
            Task { @MainActor in
                await controller.start()
                print("started on: \(String(describing: controller.port))")
                await controller.setPort(port)
                for _ in 0..<40 where controller.port != port {
                    try? await Task.sleep(nanoseconds: 150_000_000)
                }
                print("after setPort: \(String(describing: controller.port))")
                print("document now: \(controller.reloadSettings() == () ? controller.settings.port : -1)")
                // Left running on purpose: the caller checks both ports, then kills it.
                exit(0)
            }
            RunLoop.main.run()
        }

        /// Resets the configured install and prints what survived, which must be nothing.
        @MainActor
        static func resetData() {
            let controller = GatewayController()
            controller.reloadSettings()
            Task { @MainActor in
                await controller.resetData()
                try? await Task.sleep(nanoseconds: 800_000_000)
                let dir = GatewayController.configDir
                let names = (try? FileManager.default.contentsOfDirectory(atPath: dir.path)) ?? []
                print("directory: \(dir.path)")
                print("left: \(names.sorted().joined(separator: ", "))")
                print("connections: \(controller.settings.providers?.count ?? 0)")
                print("cards: \(controller.settings.cards?.count ?? 0)")
                controller.shutdown()
                exit(0)
            }
            RunLoop.main.run()
        }

        /// The local gateway the app is talking to, from the document the app itself writes.
        static func liveGateway() -> (base: URL, key: String)? {
            let file = URL(fileURLWithPath: NSHomeDirectory())
                .appendingPathComponent("Library/Application Support/passybar/settings.json")
            guard let data = try? Data(contentsOf: file),
                  let doc = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                  let port = doc["port"] as? Int,
                  let base = URL(string: "http://127.0.0.1:\(port)") else { return nil }
            return (base, doc["gateway_key"] as? String ?? "")
        }

        static func flowConnect(row key: String, key token: String?) {
            Task { @MainActor in
                let store = URL(fileURLWithPath: NSHomeDirectory())
                    .appendingPathComponent("Library/Application Support/passybar/settings.json")
                guard let data = try? Data(contentsOf: store),
                      let doc = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
                      let gatewayKey = doc["gateway_key"] as? String,
                      let port = doc["port"] as? Int else {
                    print("no gateway document at \(store.path)")
                    exit(1)
                }
                guard let row = ProviderRow.all.first(where: { $0.key == key }) else {
                    print("no row \(key); rows are: \(ProviderRow.all.map(\.key).joined(separator: ", "))")
                    exit(1)
                }
                let client = PassyClient(
                    baseURL: URL(string: "http://127.0.0.1:\(port)")!,
                    apiKey: gatewayKey
                )
                let model = OnboardingModel(connections: [])
                if let token { model.draftKey = token }
                print("row \(row.key) auth=\(row.auth) installable=\(row.installable)")
                let started = Date()
                let failure = await model.connect(row, api: client)
                let waited = String(format: "%.1f", Date().timeIntervalSince(started))
                print("after \(waited)s: \(failure ?? "connected")")
                print("connections: \(model.connections.map(\.name))")
                exit(failure == nil ? 0 : 1)
            }
            RunLoop.main.run()
        }
    }

    @MainActor
    static func runIfRequested() -> Bool {
        let args = CommandLine.arguments

        // `--export-history <file>` runs the export button's own path without a save panel.
        // A capture cannot press a button that opens NSSavePanel, and "the export is empty"
        // is a claim about the file.
        if let i = args.firstIndex(of: "--export-history"), i + 1 < args.count {
            Shell.exportHistory(to: args[i + 1])
            exit(0)
        }

        // `--awake` starts the coffee switch before the page is drawn, because the row it
        // lives in only exists while the switch is on: its sub-option, its count and the
        // sentence that names what the lid does cannot otherwise be photographed.
        if args.contains("--awake") {
            StayAwake.shared.start()
        }

        // `--set-tracing on|off` runs the collecting switch's own call and reads the
        // document back, then asks the gateway it restarts. A capture cannot press a switch,
        // and "it turned itself off again" is a claim about the file and about what the
        // running gateway believes, not about the toggle.
        if let i = args.firstIndex(of: "--set-tracing"), i + 1 < args.count {
            Shell.setTracing(args[i + 1] != "off")
            exit(0)
        }

        // `--touch-settings` writes the document twice through the panel's own encoder and
        // prints the provider fields afterwards. It is how a field the panel cannot model
        // gets caught: a write that drops `auth` turns three working subscriptions into
        // "Key missing", and nothing in the page says why.
        if args.contains("--touch-settings") {
            Shell.touchSettings()
            exit(0)
        }

        // `--login-item on|off` runs the Startup switch's own code and prints what the
        // system says afterwards. A capture cannot press it, and "registered" is a claim
        // worth reading back from the system rather than from the code that made it.
        if let i = args.firstIndex(of: "--login-item"), i + 1 < args.count {
            let want = args[i + 1] == "off" ? false : true
            let error = LoginItem.set(want)
            print("set \(want ? "on" : "off"): \(error ?? "ok")")
            print("status isOn=\(LoginItem.isOn) requiresApproval=\(LoginItem.requiresApproval)")
            exit(0)
        }

        // `--set-port <n>` changes the port through the same call the field makes, then
        // prints what the gateway is listening on and whether the old port answers.
        if let i = args.firstIndex(of: "--set-port"), i + 1 < args.count, let port = Int(args[i + 1]) {
            Shell.setPort(port)
            exit(0)
        }

        // `--reset-data` runs the Settings reset's own code against the configured directory
        // and exits. A capture cannot press a destructive button, and the one thing this
        // feature must be able to show is a directory that is genuinely empty afterwards.
        // `PASSYBAR_CONFIG_DIR` points it at a scratch copy instead of the real install.
        if args.contains("--reset-data") {
            Shell.resetData()
            exit(0)
        }

        // `--flow-connect <row> [--flow-key <token>]` runs the flow's Connect button's own
        // write, against the running gateway, and prints what came back. A capture cannot
        // press a button, so a sign-in that does nothing has to be readable rather than
        // guessed at: this calls the same `OnboardingModel.connect` the button calls.
        if let i = args.firstIndex(of: "--flow-connect"), i + 1 < args.count {
            Shell.flowConnect(
                row: args[i + 1],
                key: args.firstIndex(of: "--flow-key").flatMap { j in
                    j + 1 < args.count ? args[j + 1] : nil
                }
            )
            exit(0)
        }

        guard args.contains("--snapshot") else { return false }
        guard let outIndex = args.firstIndex(of: "--snapshot"), outIndex + 1 < args.count else {
            FileHandle.standardError.write(Data("--snapshot needs an output path\n".utf8))
            exit(2)
        }
        let outPath = args[outIndex + 1]

        // `--marks` photographs the logo sheet instead of the panel: every mark the pages can
        // draw, then every bundled file, so a wrong or missing logo is visible rather than
        // asserted.
        if args.contains("--marks") {
            var sheetTheme: Passy.Theme = .light
            if let i = args.firstIndex(of: "--theme"), i + 1 < args.count,
               let parsed = Passy.Theme(rawValue: args[i + 1]) {
                sheetTheme = parsed
            }
            Marks.render(theme: sheetTheme, to: outPath)
            exit(0)
        }

        var tab = Tab.active
        if let i = args.firstIndex(of: "--tab"), i + 1 < args.count,
           let parsed = Tab(rawValue: args[i + 1]) {
            tab = parsed
        }
        // Snapshot cannot click the range control, so it has to be settable. `--range live`
        // asks for whatever the app itself would ask for, which is the only way to photograph
        // the window a real launch uses.
        var range: TraceRange? = .oneDay
        if let i = args.firstIndex(of: "--range"), i + 1 < args.count {
            if args[i + 1] == "live" {
                range = nil
            } else if let parsed = TraceRange(rawValue: args[i + 1]) {
                range = parsed
            }
        }
        // Connections opens one row, with its form or without, so both states can be
        // photographed: `--conn-shelf subscriptions|usage|traces`, `--conn-open <row id>`,
        // `--conn-adding` reveals the fields, and `--conn-live` reads the running
        // gateway instead of drawing the page's own example.
        // `--util-range <Today…>` sets the ring's window, the way `--usage-range` sets the
        // Usage page's: a chip cannot be clicked by a capture.
        var utilityRange: String?
        if let i = args.firstIndex(of: "--util-range"), i + 1 < args.count {
            utilityRange = args[i + 1]
        }
        var connShelf: String?
        if let i = args.firstIndex(of: "--conn-shelf"), i + 1 < args.count {
            connShelf = args[i + 1]
        }
        // `--flow-connect <row>` runs the flow's Connect button's own write and prints what
        // the gateway said. A capture cannot press a button; this is the same call the button
        // makes, so a failing sign-in can be read instead of guessed at.
        var flowConnect: String?
        if let i = args.firstIndex(of: "--flow-connect"), i + 1 < args.count {
            flowConnect = args[i + 1]
        }
        var connOpen: String?
        if let i = args.firstIndex(of: "--conn-open"), i + 1 < args.count {
            connOpen = args[i + 1]
        }
        // `--conn-query <text>` filters the list: the panel has a fixed height, so a row far
        // down it cannot otherwise be photographed open.
        var connQuery: String?
        if let i = args.firstIndex(of: "--conn-query"), i + 1 < args.count {
            connQuery = args[i + 1]
        }
        // `--conn-device` draws a device code waiting, the other state a capture cannot
        // reach: it exists only between asking GitHub for a code and somebody typing it.
        var connDevice: ConnectionsModel.DevicePrompt?
        if args.contains("--conn-device") {
            connDevice = ConnectionsModel.DevicePrompt(
                rowID: connOpen ?? "copilot",
                code: "0C54-43BB",
                url: "https://github.com/login/device",
                session: "capture"
            )
        }
        // `--conn-prompt browser` draws a sign-in waiting in a browser tab: the state a
        // capture otherwise cannot reach, because it only exists between a press and an
        // answer.
        var connPrompt: ConnectionsModel.BrowserPrompt?
        if args.contains("--conn-prompt") {
            connPrompt = ConnectionsModel.BrowserPrompt(
                rowID: connOpen ?? "claude",
                session: "capture",
                url: "https://claude.ai/oauth/authorize?capture=1",
                paste: true,
                setupToken: (connOpen ?? "claude") == "claude"
            )
        }
        // Utility is the page built out of states a pointer creates, so each one is settable:
        // `--util-open <row>` reveals a subscription's month, `--util-cut Model|Card|Provider|
        // Agent` turns the ring, `--util-arranging` opens the eyes and grips, `--util-hover
        // <slice id>` lights an arc and its row, and `--util-tip <row:window|row:balance>`
        // draws one bar split into its models with the card naming them.
        var utilityOpen: String?
        if let i = args.firstIndex(of: "--util-open"), i + 1 < args.count {
            utilityOpen = args[i + 1]
        }
        var utilityCut: String?
        if let i = args.firstIndex(of: "--util-cut"), i + 1 < args.count {
            utilityCut = args[i + 1]
        }
        var utilityHover: String?
        if let i = args.firstIndex(of: "--util-hover"), i + 1 < args.count {
            utilityHover = args[i + 1]
        }
        // `--util-drag <row>` holds a row as if a grip were being dragged, so the lifted
        // state — which only a finger can otherwise produce — is photographable.
        var utilityDrag: String?
        if let i = args.firstIndex(of: "--util-drag"), i + 1 < args.count {
            utilityDrag = args[i + 1]
        }
        var utilityTip: String?
        if let i = args.firstIndex(of: "--util-tip"), i + 1 < args.count {
            utilityTip = args[i + 1]
        }
        var utilityCap: String?
        if let i = args.firstIndex(of: "--util-cap"), i + 1 < args.count {
            utilityCap = args[i + 1]
        }
        // A facet, so the clear button and the list's own empty message can be photographed.
        var utilityCard: String?
        if let i = args.firstIndex(of: "--util-card"), i + 1 < args.count {
            utilityCard = args[i + 1]
        }
        var utilityModel: String?
        if let i = args.firstIndex(of: "--util-model"), i + 1 < args.count {
            utilityModel = args[i + 1]
        }
        var utilityQuery: String?
        if let i = args.firstIndex(of: "--util-query"), i + 1 < args.count {
            utilityQuery = args[i + 1]
        }

        // `--usage-query <text>` types into the field (a date window, a day word, an id),
        // `--usage-range <Today…>` sets the mode chip, `--usage-open <id>` reveals a row's
        // trace, `--usage-tip <strip|bucket:N|id:trace|id:tokens>` hovers one of the three
        // cards, and `--usage-card/-model/-agent` select a facet. Every one of these states is
        // created by a pointer or a keystroke, so without a flag it cannot be photographed.
        var usageQuery: String?
        if let i = args.firstIndex(of: "--usage-query"), i + 1 < args.count {
            usageQuery = args[i + 1]
        }
        var usageRange: String?
        if let i = args.firstIndex(of: "--usage-range"), i + 1 < args.count {
            usageRange = args[i + 1]
        }
        var usageOpen: String?
        if let i = args.firstIndex(of: "--usage-open"), i + 1 < args.count {
            usageOpen = args[i + 1]
        }
        var usageTip: String?
        if let i = args.firstIndex(of: "--usage-tip"), i + 1 < args.count {
            usageTip = args[i + 1]
        }
        var usageCard: String?
        if let i = args.firstIndex(of: "--usage-card"), i + 1 < args.count {
            usageCard = args[i + 1]
        }
        var usageModel: String?
        if let i = args.firstIndex(of: "--usage-model"), i + 1 < args.count {
            usageModel = args[i + 1]
        }

        // The introduction flow. `--flow getstarted|newcard` opens it; the rest are the
        // states only a pointer or a wait produces, comma-separated where a row is a list.
        var setup = SetupArgs()
        if let i = args.firstIndex(of: "--flow"), i + 1 < args.count {
            setup.page = args[i + 1]
        }
        if let i = args.firstIndex(of: "--flow-query"), i + 1 < args.count {
            setup.query = args[i + 1]
        }
        if let i = args.firstIndex(of: "--flow-open"), i + 1 < args.count {
            setup.open = args[i + 1]
        }
        if let i = args.firstIndex(of: "--flow-done"), i + 1 < args.count {
            setup.done = Set(args[i + 1].split(separator: ",").map(String.init))
        }
        if let i = args.firstIndex(of: "--flow-installing"), i + 1 < args.count {
            setup.installing = Set(args[i + 1].split(separator: ",").map(String.init))
        }
        if let i = args.firstIndex(of: "--flow-name"), i + 1 < args.count {
            setup.cardName = args[i + 1]
        }
        if let i = args.firstIndex(of: "--flow-off"), i + 1 < args.count {
            setup.off = Set(args[i + 1].split(separator: ",").map(String.init))
        }
        if let i = args.firstIndex(of: "--flow-hover"), i + 1 < args.count {
            setup.hover = args[i + 1]
        }

        // `--page-height <pt>` raises the scroller's cap for a page taller than the popover,
        // so its foot can be photographed without a hand on the scroll wheel.
        var pageHeight: CGFloat = 520
        if let i = args.firstIndex(of: "--page-height"), i + 1 < args.count,
           let parsed = Double(args[i + 1]) {
            pageHeight = CGFloat(parsed)
        }
        var width: CGFloat = Passy.panelWidth
        if let i = args.firstIndex(of: "--width"), i + 1 < args.count,
           let parsed = Double(args[i + 1]) {
            width = CGFloat(parsed)
        }
        // A snapshot cannot click the appearance switch either, so both modes have
        // to be photographable without touching the user's persisted preference.
        var theme: Passy.Theme = .dark
        if let i = args.firstIndex(of: "--theme"), i + 1 < args.count,
           let parsed = Passy.Theme(rawValue: args[i + 1]) {
            theme = parsed
        }

        // `--trace <id|*>` opens a Recent requests row so its span tree is in the
        // capture; without it the tree is behind a click the snapshot cannot make.
        var openTrace: String?
        if let i = args.firstIndex(of: "--trace"), i + 1 < args.count {
            openTrace = args[i + 1]
        }

        // `--model <id>` applies a trace filter, so the narrowed view — which drops the
        // input/output columns rather than printing a split it cannot support — can be
        // photographed rather than described.
        var modelFilter: String?
        if let i = args.firstIndex(of: "--model"), i + 1 < args.count {
            modelFilter = args[i + 1]
        }
        var providerFilter: String?
        if let i = args.firstIndex(of: "--provider"), i + 1 < args.count {
            providerFilter = args[i + 1]
        }
        // `--kind subscription|usage` applies the traffic filter, which is otherwise a
        // menu a capture cannot open — and a filter nobody photographs is a filter nobody
        // has checked actually narrows the numbers.
        var kindFilter: UsageStore.TrafficKind?
        if let i = args.firstIndex(of: "--kind"), i + 1 < args.count {
            kindFilter = UsageStore.TrafficKind(rawValue: args[i + 1])
        }
        // `--source subscription|usage` narrows the catalogue by how its providers are paid
        // for — the Models tab's own filter, which no capture can open.
        // `--search <text>` fills the trace search field. A filter that can only be typed
        // into cannot be photographed, and a search that silently matches nothing looks
        // identical to one that is broken.
        var traceQuery = ""
        if let i = args.firstIndex(of: "--search"), i + 1 < args.count {
            traceQuery = args[i + 1]
        }
        // `--access-provider <id> --access on|off` switches a whole provider for this key,
        // the one action the card page performs against the gateway rather than against
        // what it already fetched.
        // `--laminar <traceId>` runs the real span read and prints the outcome, so a key
        // that "gets rejected" can be diagnosed without clicking a row: the panel only
        // ever shows the sentence it decided on, not the status behind it.
        var laminarTrace: String?
        if let i = args.firstIndex(of: "--laminar"), i + 1 < args.count {
            laminarTrace = args[i + 1]
        }
        // `--traces-save <endpoint> --traces-key <key>` exercises the card's trace
        // destination through the real store, and `--traces-clear` puts it back. The
        // settings live behind a gear the harness cannot click, and a destination that
        // is wrong is only visible in *where a span lands*, which no screenshot shows.
        var tracesSave: String?
        if let i = args.firstIndex(of: "--traces-save"), i + 1 < args.count {
            tracesSave = args[i + 1]
        }
        var tracesKey = ""
        if let i = args.firstIndex(of: "--traces-key"), i + 1 < args.count {
            tracesKey = args[i + 1]
        }
        let tracesClear = args.contains("--traces-clear")
        var accessProvider: String?
        var accessEnabled: Bool?
        if let i = args.firstIndex(of: "--access-provider"), i + 1 < args.count {
            accessProvider = args[i + 1]
        }
        if let i = args.firstIndex(of: "--access"), i + 1 < args.count {
            accessEnabled = args[i + 1] == "on"
        }
        var catalogueKindFilter: UsageStore.TrafficKind?
        if let i = args.firstIndex(of: "--source"), i + 1 < args.count {
            catalogueKindFilter = UsageStore.TrafficKind(rawValue: args[i + 1])
        }

        // `--gateway-start` boots the local gateway before rendering the Gateway tab, so
        // the capture shows the running state instead of "not running".
        let gatewayStart = args.contains("--gateway-start")

        // `--hover <tab>` forces the pointer state on a nav icon, which a capture cannot
        // produce and which is now part of how the row reads.
        var hoverTab: Tab?
        if let i = args.firstIndex(of: "--hover"), i + 1 < args.count {
            hoverTab = Tab(rawValue: args[i + 1]) ?? Tab.allCases.first { $0.label.lowercased() == args[i + 1].lowercased() }
        }

        // `--open <row>` expands one row of Connections, for the same reason.
        var openProvider: String?
        if let i = args.firstIndex(of: "--open"), i + 1 < args.count {
            openProvider = args[i + 1]
        }

        // `--providers` opens the Models provider checklist, which is a disclosure rather
        // than a menu and therefore invisible to a capture that cannot click.

        // `--picked a,b` pre-selects providers, so the "several providers" label and the
        // checked rows can be photographed without three clicks the capture cannot make.
        var pickedProviders: [String] = []
        if let i = args.firstIndex(of: "--picked"), i + 1 < args.count {
            pickedProviders = args[i + 1].split(separator: ",").map {
                $0.trimmingCharacters(in: .whitespaces)
            }
        }

        // `--toggle <modelId>` exercises the switch through the store: off, then on, with
        // the same reload the click triggers. A snapshot cannot press it, and "switch a
        // model off and it will not come back" is a state bug that a PNG cannot show.
        if let i = args.firstIndex(of: "--toggle"), i + 1 < args.count {
            toggle(args[i + 1])
            // The render path exits inside `render`; this one has to say so itself, or
            // the app falls through to `NSApplicationMain` and never comes back.
            exit(0)
        }

        // `--live` runs the tracing tab's poll for a few seconds and reports what it saw.
        // The loop is bound to the view's lifetime, which a still frame never starts, so
        // this is the only way to know it ticks at all instead of trusting the wiring.
        if args.contains("--live") {
            live()
            exit(0)
        }

        NSApplication.shared.setActivationPolicy(.accessory)
        render(
            tab: tab, width: width, range: range, theme: theme,
            to: outPath, wallpaper: args.contains("--wallpaper"),
            openTrace: openTrace, openProvider: openProvider, modelFilter: modelFilter,
            providerFilter: providerFilter, kindFilter: kindFilter,
            catalogueKindFilter: catalogueKindFilter, traceQuery: traceQuery,
            laminarTrace: laminarTrace,
            tracesSave: tracesSave, tracesKey: tracesKey, tracesClear: tracesClear,
            accessProvider: accessProvider, accessEnabled: accessEnabled,
            pickedProviders: pickedProviders,
            gatewayStart: gatewayStart, hoverTab: hoverTab,
            pageHeight: pageHeight,
            shelf: connShelf,
            connectionOpen: connOpen,
            connectionQuery: connQuery,
            connectionDevice: connDevice,
            connectionPrompt: connPrompt,
            connectionSeeds: !args.contains("--conn-live"),
            connectionAdding: args.contains("--conn-adding"),
            utilityOpen: utilityOpen,
            utilityCut: utilityCut,
            utilityRange: utilityRange,
            utilityArranging: args.contains("--util-arranging"),
            utilityHover: utilityHover,
            utilityDrag: utilityDrag,
            utilityTip: utilityTip,
            utilityCap: utilityCap,
            utilityCard: utilityCard,
            utilityModel: utilityModel,
            utilityQuery: utilityQuery,
            usageQuery: usageQuery,
            usageRange: usageRange,
            usageOpen: usageOpen,
            usageTip: usageTip,
            usageCard: usageCard,
            usageModel: usageModel,
            setup: setup
        )
        return true
    }

    /// Starts the live poll and reports whether it ticks: how many requests it saw, and
    /// how many of those arrived on the last tick.
    @MainActor
    private static func live() {
        let store = UsageStore()
        // The probe runs on the main run loop rather than behind a semaphore: the store is
        // main-actor bound, so blocking the main thread would block the very task that is
        // meant to drive it, and the probe would hang instead of reporting.
        Task {
            store.configure()
            let deadline = Date().addingTimeInterval(45)
            while Date() < deadline, store.phase == .idle || store.phase == .loading {
                try? await Task.sleep(nanoseconds: 150_000_000)
            }
            print("phase=\(store.phase) requests before: \(store.activity.count)")
            fflush(stdout)
            store.startLive()
            try? await Task.sleep(nanoseconds: 8_000_000_000)
            print("polling=\(store.isPolling) requests after: \(store.activity.count) new: \(store.freshRowIds.count)")
            store.stopLive()
            print("stopped polling=\(store.isPolling)")
            fflush(stdout)
            exit(0)
        }
        // Safety net: a probe that never finishes is worse than one that reports a timeout.
        DispatchQueue.main.asyncAfter(deadline: .now() + 75) {
            print("timeout")
            fflush(stdout)
            exit(2)
        }
        // `dispatchMain` rather than a blocking wait: main-actor work is drained from the
        // main queue, so anything that parks the main thread also parks the probe.
        dispatchMain()
    }

    /// Toggles one model off and back on through `UsageStore`, printing what the panel's
    /// own state says after each round trip.
    @MainActor
    private static func toggle(_ id: String) {
        let store = UsageStore()
        let done = DispatchSemaphore(value: 0)
        Task {
            store.configure()
            let deadline = Date().addingTimeInterval(45)
            while Date() < deadline, store.phase == .idle || store.phase == .loading {
                try? await Task.sleep(nanoseconds: 150_000_000)
            }
            @MainActor func state() -> String {
                let line = store.catalogue.first { $0.id == id }
                return "disabled=\(line?.isDisabled.description ?? "missing") error=\(store.modelError ?? "-")"
            }
            print("before: \(state())")
            await store.setModel(id, enabled: false)
            print("after off: \(state())")
            await store.setModel(id, enabled: true)
            print("after on:  \(state())")
            done.signal()
        }
        while done.wait(timeout: .now()) == .timedOut {
            RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.05))
        }
    }

    /// Dumps what the render saw: a PNG alone cannot tell you whether the numbers were real or
    /// the empty state, and it cannot tell you what the page cost.
    ///
    /// The timings are the pages' own entry points, called twice: the first call is the work a
    /// page does when it opens, the second is a redraw of the same page. A second call that
    /// costs what the first did means the page is recomputing its whole list on every pass,
    /// which is the difference between a page that appears and one that is waited for.
    @MainActor
    private static func report(_ store: UsageStore) {
        print("phase=\(store.phase) requests=\(Int(store.totals.requests)) tokens=\(Int(store.totals.tokens)) filtered=\(Int(store.filteredTotals.requests))/filteredtok=\(Int(store.filteredTotals.tokens)) activity=\(store.activity.count) shownActivity=\(store.filteredActivity.count) models=\(store.models.count) catalogue=\(store.catalogue.count) shown=\(store.catalogueRows.count) vision=\(store.visionCount) source=\(store.credentialSource)")

        func time(_ label: String, _ body: () -> Int) {
            var first = 0.0
            var second = 0.0
            var rows = 0
            for pass in 0..<2 {
                let start = CFAbsoluteTimeGetCurrent()
                rows = body()
                let cost = (CFAbsoluteTimeGetCurrent() - start) * 1000
                if pass == 0 { first = cost } else { second = cost }
            }
            print(String(format: "perf %@ open=%.1fms redraw=%.1fms rows=%d", label, first, second, rows))
        }

        time("usageRows") { store.usageRows.count }
        time("utilityRows(all)") { store.utilityRows(in: .allTime).count }
        time("ring(all)") { store.utilityContributions(in: .allTime).count }
        time("catalogueRows") { store.catalogueRows.count }
    }

    /// `"*"` means the first row that carries a trace id — the snapshot cannot click,
    /// and hard-coding a trace id would pin the capture to one seeded request.
    @MainActor
    private static func resolveTrace(_ request: String, store: UsageStore) -> String? {
        if request == "*" { return store.activity.first { $0.traceId != nil }?.traceId }
        return request.isEmpty ? nil : request
    }

    @MainActor
    private static func render(
        tab: Tab, width: CGFloat, range: TraceRange? = .oneDay,
        theme: Passy.Theme = .dark,
        to path: String, wallpaper: Bool = false,
        openTrace: String? = nil, openProvider: String? = nil,
        modelFilter: String? = nil, providerFilter: String? = nil,
        kindFilter: UsageStore.TrafficKind? = nil,
        catalogueKindFilter: UsageStore.TrafficKind? = nil,
        traceQuery: String = "",
        laminarTrace: String? = nil,
        tracesSave: String? = nil,
        tracesKey: String = "",
        tracesClear: Bool = false,
        accessProvider: String? = nil,
        accessEnabled: Bool? = nil,
        pickedProviders: [String] = [],
        gatewayStart: Bool = false, hoverTab: Tab? = nil,
        pageHeight: CGFloat = 520,
        shelf: String? = nil, connectionOpen: String? = nil, connectionQuery: String? = nil,
        connectionDevice: ConnectionsModel.DevicePrompt? = nil,
        connectionPrompt: ConnectionsModel.BrowserPrompt? = nil,
        connectionSeeds: Bool = true,
        connectionAdding: Bool = false,
        utilityOpen: String? = nil, utilityCut: String? = nil, utilityRange: String? = nil,
        utilityArranging: Bool = false,
        utilityHover: String? = nil, utilityDrag: String? = nil,
        utilityTip: String? = nil, utilityCap: String? = nil,
        utilityCard: String? = nil, utilityModel: String? = nil,
        utilityQuery: String? = nil,
        usageQuery: String? = nil, usageRange: String? = nil, usageOpen: String? = nil,
        usageTip: String? = nil, usageCard: String? = nil, usageModel: String? = nil,
        setup: SetupArgs = SetupArgs()
    ) {
        let store = UsageStore()
        store.theme = theme
        // Before `configure()`, so the first read is the one the capture asked for: a window
        // assigned after the load would photograph the old numbers under the new control.
        if let range {
            store.windowOverride = .last(range.api)
            store.windowOverrideLabel = range.shortLabel
        }
        store.modelFilter = modelFilter
        store.providerFilter = providerFilter
        store.kindFilter = kindFilter
        store.catalogueKindFilter = catalogueKindFilter
        store.traceQuery = traceQuery
        store.selectedProviders = Set(pickedProviders)

        // Populate synchronously: a snapshot that races the network would be a
        // coin flip. `configure()` + a manual await keeps it deterministic.
        // Wait for a *settled* phase, not just the first non-idle one: a render
        // that races the network captures a half-loaded panel (`phase=loading`,
        // zero rows) and looks like a bug in the UI.
        let semaphore = DispatchSemaphore(value: 0)
        // `--util-live` points the panel's store at the running gateway, which the app does on
        // launch from the port the gateway reports. A snapshot has no gateway controller, so
        // without this the page draws the cache it restored and the plan states it exists to
        // show are never fetched. The key and port are the ones the app itself stores.
        let utilLive = CommandLine.arguments.contains("--util-live")
        Task {
            if utilLive, let live = Shell.liveGateway() {
                // `attach` is the app's own path and reloads as it goes; calling `configure`
                // after it would ask the gateway for everything twice.
                await store.attach(toGateway: live.base, key: live.key)
            } else {
                store.configure()
            }
            // Deadline-based, not iteration-based: the client allows 30s for a
            // cold request, so a fixed 120-iteration loop gave up at 18s and
            // photographed `phase=loading`.
            let deadline = Date().addingTimeInterval(45)
            while Date() < deadline {
                switch store.phase {
                case .ready, .needsSetup:
                    if tracesClear || tracesSave != nil {
                        if let id = store.selfKeyId {
                            if tracesClear {
                                await store.clearKeyTraces(for: id)
                                print(
                                    "traces result=cleared endpoint=\(store.keyTraces?.endpoint ?? "nil") "
                                    + "effective=\(store.keyTraces?.effective ?? "?")"
                                )
                            } else if let tracesSave {
                                let ok = await store.saveKeyTraces(
                                    endpoint: tracesSave, key: tracesKey, for: id
                                )
                                print(
                                    "traces result=\(ok ? "saved" : "failed") "
                                    + "endpoint=\(store.keyTraces?.endpoint ?? "nil") "
                                    + "effective=\(store.keyTraces?.effective ?? "?") "
                                    + "error=\(store.tracesError ?? "none")"
                                )
                            }
                        }
                    }
                    if let laminarTrace, let config = Credentials.laminar() {
                        do {
                            let spans = try await Laminar.spans(traceId: laminarTrace, config: config)
                            print(
                                "laminar trace=\(laminarTrace) host=\(config.baseURL.host ?? "?") "
                                + "keyTail=\(config.apiKey.suffix(4)) spans=\(spans.count)"
                            )
                        } catch {
                            print(
                                "laminar trace=\(laminarTrace) host=\(config.baseURL.host ?? "?") "
                                + "keyTail=\(config.apiKey.suffix(4)) "
                                + "error=\((error as? LocalizedError)?.errorDescription ?? error.localizedDescription)"
                            )
                        }
                    }
                    if let accessProvider, let accessEnabled {
                        await store.setProviderAccess(accessProvider, enabled: accessEnabled)
                        print(
                            "access provider=\(accessProvider) enabled=\(accessEnabled) "
                            + "now=\(store.providerEnabled(accessProvider)) "
                            + "error=\(store.modelError ?? "none")"
                        )
                    }
                    semaphore.signal()
                    return
                case .failed:
                    // Give a transient failure one more attempt before we
                    // photograph the error state.
                    await store.refresh()
                    if case .failed = store.phase {
                        semaphore.signal()
                        return
                    }
                case .idle, .loading:
                    break
                }
                try? await Task.sleep(nanoseconds: 150_000_000)
            }
            semaphore.signal()
        }
        // The task is @MainActor; pumping the runloop lets it run.
        while semaphore.wait(timeout: .now()) == .timedOut {
            RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.05))
        }

        // Clear, not black: the panel is translucent now, and painting black
        // underneath would hide exactly what wants checking. `--wallpaper` puts a
        // harsh backdrop in the view tree so the capture shows real transparency
        // and text contrast. It cannot prove the *blur* (an offscreen
        // NSVisualEffectView has no window behind it to sample) — only that the
        // panel is see-through and still readable.
        // The snapshot never supervises a gateway for real unless asked: a capture run
        // that left a process behind after exiting would be a diagnostic that changes the
        // machine it is describing.
        let gateway = GatewayController()
        gateway.reloadSettings()
        if gatewayStart {
            // `render` is synchronous — it is called from the launch hook — so the async
            // start is pumped to completion here rather than awaited. Bounded, because a
            // capture that can hang on a helper that never reports a port is worse than a
            // capture that photographs "not running".
            var started = false
            Task { @MainActor in
                await gateway.start()
                started = true
            }
            let deadline = Date().addingTimeInterval(8)
            while !started, Date() < deadline {
                RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.05))
            }

            // Point the reads at the port the helper reported, exactly as the panel does
            // on launch. Without this a capture photographs the *config file's* address,
            // which may be nothing at all — or worse, another server on the same port.
            if let port = gateway.port {
                var attached = false
                Task { @MainActor in
                    await store.attach(toGateway: URL(string: "http://127.0.0.1:\(port)")!)
                    attached = true
                }
                let attachDeadline = Date().addingTimeInterval(25)
                // Two conditions: the attach call returned, and the store settled again.
                // Photography of a `.loading` panel is the failure mode this whole pump
                // exists to prevent.
                while Date() < attachDeadline {
                    RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.05))
                    if attached, store.phase == .ready || store.phase == .needsSetup { break }
                }
            }
        }

        let panel = PassyBarView(
            store: store,
            initialTab: tab,
            initialOpenTrace: openTrace.flatMap { resolveTrace($0, store: store) },
            initialOpenProvider: openProvider,
            initialHoverTab: hoverTab,
            contentMaxHeight: pageHeight,
            shelf: shelf,
            connectionOpen: connectionOpen,
            connectionQuery: connectionQuery,
            connectionPrompt: connectionPrompt,
            connectionDevice: connectionDevice,
            connectionSeeds: connectionSeeds,
            connectionAdding: connectionAdding,
            utilityOpen: utilityOpen,
            utilityCut: utilityCut,
            utilityRange: utilityRange,
            utilityArranging: utilityArranging,
            utilityHover: utilityHover,
            utilityQuery: utilityQuery,
            utilityDrag: utilityDrag,
            utilityTip: utilityTip,
            utilityCap: utilityCap,
            utilityCard: utilityCard,
            utilityModel: utilityModel,
            usageQuery: usageQuery,
            usageRange: usageRange,
            usageOpen: usageOpen,
            usageTip: usageTip,
            usageCard: usageCard,
            usageModel: usageModel,
            setup: setup,
            modelsLive: CommandLine.arguments.contains("--models-live"),
            modelsQuery: CommandLine.arguments.firstIndex(of: "--models-search").flatMap { i in
                i + 1 < CommandLine.arguments.count ? CommandLine.arguments[i + 1] : nil
            } ?? "",
            gateway: gateway
        )
            .frame(width: width)

        let root = Group {
            if wallpaper {
                ZStack {
                    // Neutral, mid-luminance, slightly cool — a typical desktop
                    // rather than a saturated gradient. A purple backdrop makes
                    // every violet series colour look identical and every scrim
                    // look correct, which is useless for judging either.
                    LinearGradient(
                        colors: [
                            Color(red: 0.28, green: 0.33, blue: 0.40),
                            Color(red: 0.45, green: 0.47, blue: 0.50),
                            Color(red: 0.62, green: 0.58, blue: 0.52),
                        ],
                        startPoint: .topLeading, endPoint: .bottomTrailing
                    )
                    panel
                }
            } else {
                panel.background(Color.clear)
            }
        }

        // How long the page takes to build and lay out. A capture is the closest thing to a
        // page swap this app has off screen: same views, same data, and a number that says
        // whether opening the page costs ten milliseconds or ten seconds.
        let pageStart = CFAbsoluteTimeGetCurrent()
        let host = NSHostingView(rootView: root)
        host.frame = NSRect(x: 0, y: 0, width: width, height: 10)
        host.layoutSubtreeIfNeeded()
        let firstFrame = (CFAbsoluteTimeGetCurrent() - pageStart) * 1000

        // A page that reads the gateway when it appears needs the run loop to turn before
        // the pixels are taken. `--conn-live` asks for that; every other capture renders the
        // first frame exactly as it always did.
        if CommandLine.arguments.contains("--conn-live")
            || CommandLine.arguments.contains("--models-live") {
            // A catalogue read is a second network round trip after the first frame, so the
            // pump is long enough for the Models page to replace its design rows.
            let deadline = Date().addingTimeInterval(6)
            while Date() < deadline {
                RunLoop.current.run(mode: .default, before: Date().addingTimeInterval(0.05))
            }
        }

        let fitting = host.fittingSize
        let height = max(fitting.height, 120)
        host.frame = NSRect(x: 0, y: 0, width: width, height: height)
        let sizeStart = CFAbsoluteTimeGetCurrent()
        host.layoutSubtreeIfNeeded()
        let fullLayout = (CFAbsoluteTimeGetCurrent() - sizeStart) * 1000
        print(String(format: "page first=%.1fms layout=%.1fms height=%.0f", firstFrame, fullLayout, height))

        let scale: CGFloat = 2
        let pixelWidth = Int(host.bounds.width * scale)
        let pixelHeight = Int(host.bounds.height * scale)
        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: pixelWidth,
            pixelsHigh: pixelHeight,
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: true,
            isPlanar: false,
            colorSpaceName: .deviceRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        ) else {
            FileHandle.standardError.write(Data("could not allocate bitmap\n".utf8))
            exit(3)
        }
        rep.size = host.bounds.size
        host.cacheDisplay(in: host.bounds, to: rep)

        // `--wallpaper` composites a bright banner behind the panel, because a
        // transparent panel photographed on nothing is indistinguishable from a
        // broken one and says nothing about whether white text stays readable.
        // It cannot prove the *blur* (an offscreen NSVisualEffectView has no
        // backdrop to sample); it proves opacity and contrast.
        guard let data = rep.representation(using: .png, properties: [:]) else {
            FileHandle.standardError.write(Data("could not encode PNG\n".utf8))
            exit(3)
        }
        // The gateway helper is a child process and this process is about to exit.
        // Without this it outlives the capture, holding a port and proxying for a panel
        // that no longer exists. The same holds for the coffee switch: `exit` below skips
        // `applicationWillTerminate`, so a capture that started it would leave the Mac unable
        // to sleep, which is the one thing that must never outlive this app.
        gateway.shutdown()
        StayAwake.shared.stop()
        do {
            try data.write(to: URL(fileURLWithPath: path))
            print("wrote \(path) (\(Int(width))x\(Int(height)) @2x)")
        } catch {
            FileHandle.standardError.write(Data("write failed: \(error)\n".utf8))
            exit(4)
        }

        Self.report(store)
        RunLoop.current.run(until: Date().addingTimeInterval(0.3))
        exit(0)
    }
}
