import AppKit
import SwiftUI

/// The four destinations.
enum Tab: String, CaseIterable, Identifiable {
    case active, tracing, models, providers, cards, gateway

    var id: String { rawValue }

    var label: String {
        switch self {
        case .active: "Utility"
        case .models: "Models"
        case .tracing: "Usage"
        case .providers: "Connections"
        case .cards: "Cards"
        case .gateway: "Settings"
        }
    }

    /// Navigation icon. Each one is the shape of what the tab holds, not a generic
    /// glyph: a bar chart for usage, a stack for the catalogue, a pulse for traces.
    /// `label` stays the accessibility name and the tooltip.
    var symbol: String {
        // The reference's set, in its order, as outlines: the icons are line drawings on
        // both sides, and a filled SF glyph next to a stroked one reads as two families.
        switch self {
        // The pie, a slice cut out of it: this page is the ring — where the spend went.
        case .active: "chart.pie"
        // A grid of cells: the catalogue is a table of models, one cell each.
        case .models: "square.grid.2x2"
        // The bar chart: this page is a log over time, and the axis is the thing it adds.
        case .tracing: "chart.bar"
        // Books on a shelf, because a connection is a library of accounts rather than a
        // socket: the plug said "plug something in", which is the flow's job, not this page's.
        case .providers: "books.vertical"
        // A card is a key: the shape of the thing a person copies into an agent.
        case .cards: "creditcard"
        // The gear, and the name "Settings": this page is where the gateway's address,
        // port and trace collector live, which is the whole of what a settings page is
        // for. The separate Setup page it duplicated is gone.
        case .gateway: "gearshape"
        }
    }
}

/// The popover shell.
///
/// Geometry follows the prototype exactly: 430pt wide, 48pt header with 20pt
/// gutters, 20pt content padding, and a segmented control whose *selected*
/// segment is darker than its track.
struct PassyBarView: View {
    /// Deliberately the store, not `@Environment`. This view is where the theme is
    /// *applied*, and an environment modifier reaches descendants only — so reading
    /// the environment here would always return the default and leave the panel's own
    /// background stuck in dark mode while its children switched.
    private var theme: Passy.Theme { store.theme }

    @State private var store: UsageStore
    /// The range sheet, drawn over the content so the panel itself does not move.
    private let initialHoverTab: Tab?
    @State private var tab: Tab
    /// Where the page is parked when it opens. Set before the frame the page is drawn in,
    /// so a tool page opens at its content instead of drawing the top of the page and then
    /// jumping down.
    @State private var scrollTarget: String?
    @State private var modelsVisible = 0
    @State private var modelsTotal = 0
    /// The introduction flow, when one is running. Owned here because it replaces the whole
    /// panel — no title, no tabs — and because it is entered from two places: Settings, and
    /// the Cards page's `+`.
    @State private var step: SetupStep?
    /// One first run per session, not one per fetch.
    @State private var autoStarted = false
    /// Where closing the flow lands: the page that opened it. Settings' doors return to
    /// Utility (where a new key's budget lives); the Cards page's `+` returns to Cards, so
    /// the card it just minted is on screen.
    @State private var flowReturn: Tab = .active
    /// One model for both pages of the flow, and one that outlives a tab switch: coming back
    /// to the flow should show the rows you already added, not an empty list.
    @State private var onboarding: OnboardingModel
    /// The card page three is about. Written once, when Create card is pressed, because a key
    /// that changes while it is on screen is a key the reader may have half-copied.
    @State private var minted: CardRecord?
    /// The panel's frame on screen, for menus drawn inside it.
    @State private var panelFrame: CGRect = .zero
    /// Whether the card is being written to the gateway's document.
    @State private var creating = false
    /// The cards themselves, lifted out of the page so the flow's second page can add one and
    /// the Cards page can show it. The design keeps this in a store for the same reason.
    @State private var cards: CardsModel
    /// Capture-only: which flow state to draw, and the states a pointer would have produced.
    private let setup: SetupArgs
    /// Handed to the tracing tab so one row renders already open. Only the snapshot
    /// uses it today: the panel itself opens rows by click.
    private let initialOpenTrace: String?
    /// Capture-only, the same reason as Utility's: every state on the Usage page is created
    /// by a pointer or a keystroke — a typed window, an open row, a hovered bar, a filtered
    /// facet — so each one has a flag rather than a description.
    private let usageQuery: String?
    private let usageRange: String?
    private let usageOpen: String?
    private let usageTip: String?
    private let usageCard: String?
    private let usageModel: String?
    /// Same purpose as `initialOpenTrace`, one tab over.
    private let initialOpenProvider: String?
    /// How tall the scroller may grow. 520 is the live panel's limit; a capture can raise it
    /// to photograph a page that is taller than the popover, which is the only way to see
    /// the foot of Settings without scrolling by hand.
    private let contentMaxHeight: CGFloat
    /// Capture-only: which Connections list to render, and which row is open (with its form
    /// showing or not). The harness cannot click, and a panel that is never photographed is
    /// never checked.
    private let initialShelf: String?
    /// Which Connection shelf is showing. Seeded from the capture flag, then moved by the
    /// links that point at one: a card's "add one under Traces" has to land on the spans
    /// shelf, not on Subscriptions, or it is a link to the wrong half of the page.
    @State private var shelf: ConnShelf
    private let initialConnectionOpen: String?
    /// A filter the capture starts with, so a row far down a fixed-height list can be
    /// photographed open. Empty in the running panel.
    private let initialConnectionQuery: String?
    private let initialConnectionPrompt: ConnectionsModel.BrowserPrompt?
    private let initialConnectionDevice: ConnectionsModel.DevicePrompt?
    private let initialConnectionSeeds: Bool
    private let initialConnectionAdding: Bool
    /// Capture-only, same reason: Utility's states are all created by a pointer — a row's
    /// month, a turned ring, the arranging eyes, a lit arc, a split bar.
    private let utilityOpen: String?
    private let utilityCut: String?
    private let utilityRange: String?
    private let utilityArranging: Bool
    private let utilityHover: String?
    /// Capture-only: what the Utility page's search field starts with, so a filtered list can
    /// be photographed the same way the Usage page's can.
    private let utilityQuery: String?
    /// Capture-only: a row held mid-drag.
    private let utilityDrag: String?
    private let utilityTip: String?
    private let utilityCap: String?
    private let utilityCard: String?
    private let utilityModel: String?
    /// The local gateway. It outlives this view: the popover is rebuilt on every open, and
    /// a gateway that stopped with it would drop its port each time the panel closed.
    private let gateway: GatewayController
    /// `--models-live` reads the running gateway's catalogue instead of the page's cache.
    /// A capture otherwise has no port and draws yesterday's rows, which is how two retired
    /// models stayed on the page long after the gateway stopped listing them.
    private let modelsLive: Bool
    /// A capture's search text for the Models page.
    private let modelsQuery: String
    /// A capture draws the Connections page's design (its own three accounts) unless
    /// `--conn-live` asks for the gateway's, because a screenshot that changes with
    /// whatever is connected on the machine taking it is not a reference.

    /// The client the Connections page reads and writes through, when a gateway is up.
    private var connectionsAPI: PassyClient? {
        // Not gated on `connectionLive` any more. That flag exists to draw the reference set
        // of accounts in a capture, and it was also the switch that turned the live client
        // off: in the app the pages held `nil`, and every sign-in returned at its own
        // `guard let api` without saying anything, which is a button that does nothing.
        // A capture has no gateway port, so it stays offline without needing the flag.
        if modelsLive, let live = Self.runningGateway() {
            return PassyClient(baseURL: live.base, apiKey: live.key)
        }
        guard let port = gateway.port else { return nil }
        let key = gateway.settings.gatewayKey
        guard !key.isEmpty, let base = URL(string: "http://127.0.0.1:\(port)") else { return nil }
        return PassyClient(baseURL: base, apiKey: key)
    }

    /// The gateway this machine is running, read from the document the app writes: a capture
    /// has no live controller, and asking a port it does not own is the only other way in.
    private static func runningGateway() -> (base: URL, key: String)? {
        let file = URL(fileURLWithPath: NSHomeDirectory())
            .appendingPathComponent("Library/Application Support/passybar/settings.json")
        guard let data = try? Data(contentsOf: file),
              let doc = try? JSONSerialization.jsonObject(with: data) as? [String: Any],
              let port = doc["port"] as? Int,
              let base = URL(string: "http://127.0.0.1:\(port)") else { return nil }
        return (base, doc["gateway_key"] as? String ?? "")
    }

    /// The flow's client. Not switched off for captures the way the Connections page's is:
    /// that page draws a reference set of accounts, while the flow is the thing that does the
    /// connecting, and a capture of it that cannot connect is a capture of a dead button.
    /// Hands the flow the connections the gateway actually holds.
    ///
    /// Through `/v1/providers` rather than the settings document, because that route is the
    /// one that resolves a subscription's plan and address out of the stored credential and
    /// the CLI it came from: the document keeps only the account, so a flow built from it
    /// printed the catalogue's guess for a plan. Best effort -- with no gateway answering, the
    /// document is still better than nothing.
    private func refreshFlowConnections() async {
        if let api = flowAPI, let live = try? await api.providers() {
            onboarding.apply(live)
            return
        }
        onboarding.apply(gateway.settings.providers ?? [])
    }

    private var flowAPI: PassyClient? {
        if modelsLive, let live = Self.runningGateway() {
            return PassyClient(baseURL: live.base, apiKey: live.key)
        }
        guard let port = gateway.port else { return nil }
        let key = gateway.settings.gatewayKey
        guard !key.isEmpty, let base = URL(string: "http://127.0.0.1:\(port)") else { return nil }
        return PassyClient(baseURL: base, apiKey: key)
    }

    /// After a provider lands: the document changed, so the panel's copy of it is stale, and
    /// the flow's second page is built from the providers that now exist.
    private func reloadAfterConnect() async {
        gateway.reloadSettings()
        // The flow's model is built once, so a connection made behind its back -- here, on
        // the Connections page, or in an earlier run of the app -- has to be handed to it.
        // Without this the flow kept showing the list it was constructed with, which is how
        // providers from a previous install were offered for a card that could not use them.
        await refreshFlowConnections()
        guard let port = gateway.port else { return }
        await store.attach(
            toGateway: URL(string: "http://127.0.0.1:\(port)")!,
            key: gateway.settings.gatewayKey
        )
    }

    init(
        store: UsageStore? = nil,
        initialTab: Tab = .active,
        initialRange: TraceRange? = nil,
        initialOpenTrace: String? = nil,
        initialOpenProvider: String? = nil,
        initialHoverTab: Tab? = nil,
        contentMaxHeight: CGFloat = 520,
        shelf: String? = nil,
        connectionOpen: String? = nil,
        connectionQuery: String? = nil,
        connectionPrompt: ConnectionsModel.BrowserPrompt? = nil,
        connectionDevice: ConnectionsModel.DevicePrompt? = nil,
        connectionSeeds: Bool = false,
        connectionAdding: Bool = false,
        utilityOpen: String? = nil,
        utilityCut: String? = nil,
        utilityRange: String? = nil,
        utilityArranging: Bool = false,
        utilityHover: String? = nil,
        utilityQuery: String? = nil,
        utilityDrag: String? = nil,
        utilityTip: String? = nil,
        utilityCap: String? = nil,
        utilityCard: String? = nil,
        utilityModel: String? = nil,
        usageQuery: String? = nil,
        usageRange: String? = nil,
        usageOpen: String? = nil,
        usageTip: String? = nil,
        usageCard: String? = nil,
        usageModel: String? = nil,
        setup: SetupArgs = SetupArgs(),
        modelsLive: Bool = false,
        modelsQuery: String = "",
        gateway: GatewayController? = nil
    ) {
        self.gateway = gateway ?? GatewayController()
        self.modelsLive = modelsLive
        self.modelsQuery = modelsQuery
        let resolved = store ?? UsageStore()
        // Set before the first fetch so the capture does not photograph one window and
        // then immediately reload into another.
        if let initialRange {
            resolved.windowOverride = .last(initialRange.api)
            resolved.windowOverrideLabel = initialRange.shortLabel
        }
        _store = State(initialValue: resolved)
        _tab = State(initialValue: initialTab)
        _scrollTarget = State(initialValue: resolved.scrollUpForTools
            ? PageScrollAnchor.content(for: initialTab)
            : nil)
        self.setup = setup
        // `--card-new` predates the flow: it named the Cards page's inline form, which is now
        // the flow's second page. Kept as an alias so the older captures still work.
        _autoStarted = State(initialValue: false)
        _step = State(initialValue: setup.step
            ?? (CommandLine.arguments.contains("--card-new") ? .newCard : nil))
        _onboarding = State(initialValue: OnboardingModel(
            query: setup.query ?? "",
            editing: setup.open,
            done: setup.done,
            installing: setup.installing,
            cardName: setup.cardName ?? "Default",
            providersOff: setup.off
        ))
        _cards = State(initialValue: CardsModel.seeded())
        // Page three is about a card, so a capture of it needs one: the flow has not been
        // through Create card, and a key minted in a view body would change on every redraw.
        _minted = State(initialValue: setup.step == .firstRequest
            ? CardRecord(
                id: "capture",
                name: setup.cardName ?? "Default",
                key: CardsModel.newKey(),
                providers: [],
                traces: []
            )
            : nil)
        self.initialOpenTrace = initialOpenTrace
        self.initialOpenProvider = initialOpenProvider
        self.initialHoverTab = initialHoverTab
        self.contentMaxHeight = contentMaxHeight
        self.initialShelf = shelf
        _shelf = State(initialValue: shelf.flatMap(ConnShelf.init(flag:))
            ?? shelf.flatMap(ConnShelf.init(rawValue:))
            ?? .subscriptions)
        self.initialConnectionOpen = connectionOpen
        self.initialConnectionQuery = connectionQuery
        self.initialConnectionPrompt = connectionPrompt
        self.initialConnectionDevice = connectionDevice
        self.initialConnectionSeeds = connectionSeeds
        self.initialConnectionAdding = connectionAdding
        self.utilityOpen = utilityOpen
        self.utilityCut = utilityCut
        self.utilityRange = utilityRange
        self.utilityArranging = utilityArranging
        self.utilityHover = utilityHover
        self.utilityQuery = utilityQuery
        self.utilityDrag = utilityDrag
        self.utilityTip = utilityTip
        self.utilityCap = utilityCap
        self.utilityCard = utilityCard
        self.utilityModel = utilityModel
        self.usageQuery = usageQuery
        self.usageRange = usageRange
        self.usageOpen = usageOpen
        self.usageTip = usageTip
        self.usageCard = usageCard
        self.usageModel = usageModel
    }

    var body: some View {
        Group {
            if let step {
                flowPanel(step)
            } else {
                tabbedPanel
            }
        }
        // The window's own frame, for the menus drawn inside it: a list opened near the floor
        // has to know where the floor is.
        .background {
            GeometryReader { proxy in
                let frame = proxy.frame(in: .global)
                Color.clear
                    .onAppear { panelFrame = frame }
                    .onChange(of: frame) { _, new in panelFrame = new }
            }
        }
        .environment(\.chipMenuPanel, panelFrame)
        .frame(width: Passy.panelWidth)
        .background(panelBackground)
        // No border, in any theme. The popover draws its own edge and a stroke a point
        // inside it is a second outline: on an opaque surface it reads as a seam under the
        // arrow, and on glass it drew a hairline around a surface whose whole point is that
        // it has no edge of its own.
        .clipShape(RoundedRectangle(cornerRadius: 20, style: .continuous))
        // Every leaf reads the theme from the environment, so this one modifier is
        // what makes the whole tree repaint when the switch flips.
        .passyTheme(store.theme)
        // Drives the window's own `NSAppearance`, which is what the popover material
        // and every system control sample. Without this a light scrim sat on top of a
        // dark `.popover` material and produced a grey panel rather than a light one.
        //
        // Glass shares the window's appearance. The window is pinned to the dark material
        // (`App.applyBezelTint`), and the content used to ask for light while the material
        // was dark: every native piece inside — a field's caret, a selection, a focus ring,
        // the list's own chrome — drew in the scheme the material does not use. One
        // appearance for both is what keeps a translucent panel one surface.
        .preferredColorScheme(store.theme == .light ? .light : .dark)
        .task {
            // The last state first, then the reads: a panel that opens on yesterday's rows
            // and replaces them is a window; one that opens on nothing is a blank page.
            store.loadCache()
            if case .idle = store.phase { store.configure() }
            store.startPolling()
        }
        // The gateway reports the port it actually bound, and the reads follow it. A port
        // that belongs to another process then shows up as a conflict on the gateway page
        // instead of as another server's numbers under this app's title.
        .task(id: gateway.port) {
            guard let port = gateway.port else { return }
            await store.attach(
                toGateway: URL(string: "http://127.0.0.1:\(port)")!,
                key: gateway.settings.gatewayKey
            )
            // One-time repair of connections whose key an older build stored in the
            // Keychain, where this gateway cannot read it. Cheap when there is nothing to
            // move: one file check per connection.
            await gateway.migrateLegacySecrets()
        }
        // A first run opens the errand itself. A gateway with no providers and no cards is an
        // empty install, and an empty panel is not a place to be standing when the only useful
        // thing you can do is the flow.
        //
        // Its own task, not the one above: that one is keyed on the port and does not run at
        // all while the port is unknown, which is exactly when a fresh install opens its panel.
        // This waits for the gateway, because the panel can be opened before it has bound.
        .task {
            while gateway.port == nil, !Task.isCancelled {
                try? await Task.sleep(nanoseconds: 120_000_000)
            }
            // Providers are the test, not cards: a key with nothing behind it routes nowhere,
            // and "you have no provider" is the one state the flow exists to leave.
            guard gateway.port != nil, !autoStarted, step == nil,
                  (gateway.settings.providers ?? []).isEmpty else { return }
            autoStarted = true
            flowReturn = .active
            beginFlow(.getStarted)
        }
        .onReceive(NotificationCenter.default.publisher(for: .passyRefreshTick)) { _ in
            Task { await store.refreshQuietly() }
        }
        .onReceive(NotificationCenter.default.publisher(for: .passyOpenTab)) { note in
            guard let raw = note.object as? String, let next = Tab(rawValue: raw) else { return }
            select(next)
        }
        // A reset leaves nothing to look at, so it leaves the page too: the panel opens on
        // the flow a first run opens on.
        .onReceive(NotificationCenter.default.publisher(for: .passyDidReset)) { _ in
            gateway.reloadSettings()
            cards = CardsModel.seeded()
            autoStarted = true
            flowReturn = .active
            beginFlow(.getStarted)
        }
        // The Cards page draws the document's cards, not a seed: a card made in an earlier
        // session is still the key an agent is presenting, so it has to be on the page.
        .onChange(of: gateway.settings.cards) { _, _ in
            loadCards()
        }
        // A provider added on Connections is a choice the card editor has to offer, and the
        // reason a card created from the flow opens with its providers tickable.
        .onChange(of: gateway.settings.providers) { _, _ in
            loadCards()
        }
        // A subscription's plan lives in the gateway's provider answer, not in the document.
        // It arrives with the same poll the Utility page reads, so the card editor's second
        // line has to follow it rather than stay on the bare account.
        .onChange(of: planSignature) { _, _ in
            loadCards()
        }
        .task {
            while gateway.port == nil { try? await Task.sleep(for: .milliseconds(120)) }
            loadCards()
        }
    }

    /// The plan the gateway last read for each connection, as a value that changes only when
    /// one of them does. The poll replaces the dictionary on every pass, so the dictionary
    /// itself would reload the cards on every pass.
    private var planSignature: String {
        let live = store.providers
            .map { "\($0.id):\($0.plan ?? "")" }
            .sorted()
            .joined(separator: ",")
        let plans = store.planProviders
            .map { "\($0.key):\($0.value.plan ?? "")" }
            .sorted()
            .joined(separator: ",")
        return live + "|" + plans
    }

    /// The cards page, with the provider list's second line: a subscription's plan and the
    /// address it spends, or a key's last four. The plan is not in the settings document, so
    /// it is read from the gateway's own provider answer, the same one the Utility page uses.
    private func loadCards() {
        let live = Dictionary(
            store.providers.map { ($0.id, $0) },
            uniquingKeysWith: { _, latest in latest }
        )
        cards.load(
            gateway.settings.cards ?? [],
            providers: gateway.settings.providers ?? [],
            plan: { key in
                if let row = live[key] {
                    if let plan = row.plan, !plan.trimmingCharacters(in: .whitespaces).isEmpty {
                        return plan
                    }
                    return store.planEntry(for: row.provider)?.plan
                }
                return store.planEntry(for: key)?.plan
            }
        )
    }

    /// The panel as every page knows it: a title with the destinations beside it, then the
    /// page, then — in Settings — the appearance switch on the floor.
    private var tabbedPanel: some View {
        VStack(spacing: 0) {
            // No rule under the header. It cut the popover into three bands and
            // competed with the arrow above it; the title's weight already
            // separates the header from the content.
            header

            // Content is independent of connection state: the tabs are always
            // live and each one decides whether it has data. Gating the whole
            // body on `phase` is what made every tab render Setup before.
            ScrollViewReader { proxy in
            ScrollView(.vertical) {
                content
                    // A short page has no scroll distance to park its tools above the
                    // fold, so Cards with two cards could not move its header off. 800
                    // clears the 688 panel, its 36pt header and the tallest tool row,
                    // leaving real scroll travel above the content on every tool page.
                    .frame(
                        minHeight: store.scrollUpForTools && tab != .gateway ? 800 : 0,
                        alignment: .top
                    )
                    // The page's one gutter. It was 16 on each side, and every row inside
                    // already carries its own inset, so the list sat 30pt off the panel's
                    // edge on both sides with nothing in it. 10 puts the rows where the eye
                    // expects a list in a window this size.
                    .padding(.horizontal, PageRowMetrics.gutter)
                    // 14pt under a 48pt header read as a gap between two unrelated
                    // things. The rows now start close enough to the title to belong
                    // to it, and the reclaimed height shows more content.
                    //
                    // 2pt on a 40pt header, down from 4pt on 48. The header is
                    // vertically centred, so its height is dead space on *both* sides of
                    // the title: 48pt put 12pt of nothing above the icons and 12pt below
                    // the title, and the first row then had its own 4pt. The title now
                    // sits close enough to the content to read as its heading.
                    .padding(.top, 0)
                    .padding(.bottom, 16)
            }
            .scrollIndicators(.never)
            // One height for the whole app: the flow's own, so the window does not resize
            // when you leave Get started or move between a short page and a long one. A
            // panel that changes size per tab reads as a different window each time.
            .frame(maxHeight: .infinity)
            // The position is a layout input, not an animation: the first frame of a
            // page already has its content at the top, rather than the tools and a jump.
            .scrollPosition(id: $scrollTarget, anchor: .top)
            // Opening the panel again must not inherit the tools left on screen from the
            // previous visit. The scroll target can already equal this page's anchor, so
            // assigning it again is a no-op; scroll explicitly after the view is laid out.
            .onReceive(NotificationCenter.default.publisher(for: NSPopover.didShowNotification)) { _ in
                guard store.scrollUpForTools else { return }
                let anchor = PageScrollAnchor.content(for: tab)
                DispatchQueue.main.async {
                    proxy.scrollTo(anchor, anchor: .top)
                }
            }
            // The same retry for a page change whose new anchor is not registered on the
            // frame that swaps the page.
            .onChange(of: tab) { _, next in
                guard store.scrollUpForTools else { return }
                let anchor = PageScrollAnchor.content(for: next)
                DispatchQueue.main.async {
                    proxy.scrollTo(anchor, anchor: .top)
                }
            }
            }

            // The appearance switch belongs to Settings, and to nothing else: it is a
            // preference of the panel, reached from the page that names preferences, and
            // repeating it in every page's corner made it look like a fact about each page.
            // In Settings it sits outside the scroller, on the floor, where a window's own
            // control belongs.
            if tab == .gateway {
                appearanceFoot
            }
        }
        .frame(height: Self.flowHeight(.getStarted))
        .onChange(of: store.scrollUpForTools) { _, on in
            scrollTarget = on ? PageScrollAnchor.content(for: tab) : nil
        }
    }

    /// A flow, which is not a page. No title, no destinations, no appearance switch — those
    /// all belong to the panel you are browsing, and a flow is a single errand. What replaces
    /// them is the close control in the corner the nav strip's right edge used to hold.
    ///
    /// The height is the design's 516 rather than the panel's 520: the flow's own foot lands
    /// where a page's foot lands, and a first-run window that changed size between steps
    /// would read as two windows.
    private func flowPanel(_ step: SetupStep) -> some View {
        ZStack(alignment: .topTrailing) {
            ZStack(alignment: .topLeading) {
                Group {
                    switch step {
                    case .getStarted:
                        GetStartedScreen(
                            model: onboarding,
                            onContinue: { self.step = .newCard },
                            hovered: setup.hover,
                            api: flowAPI,
                            onConnected: reloadAfterConnect
                        )
                    case .newCard:
                        CreateCardScreen(
                            model: onboarding,
                            onCreate: createCard,
                            onAddProvider: { self.step = .getStarted },
                            creating: creating
                        )
                    case .firstRequest:
                        FirstRequestScreen(
                            card: minted ?? previewCard,
                            // The default rather than a guess: the panel's own default port
                            // is 3201, and a captured page printing a different number than
                            // the Settings page would be the one thing on it that is wrong.
                            port: String(gateway.port ?? GatewaySettings.defaults.port),
                            model: firstModel,
                            choices: providerChoices,
                            onDone: finishFlow
                        )
                        // The card is drawn by the same component the Cards page uses, and
                        // that component needs the connections to name the marks it draws. On
                        // a first run this page can arrive before the store has any, which is
                        // how a card holding Claude, Passy and Codex drew three generic marks
                        // and looked like somebody else's card.
                        .task {
                            if store.providers.isEmpty {
                                await store.refreshQuietly()
                            }
                        }
                    }
                }
                // The gutters belong to the pages, not to this shell: a row's hover highlight
                // reaches 8pt past its gutter, and a scroller inset by the gutter would clip
                // that bleed off. So each page pads what it must and lets the list run edge to
                // edge.
                .padding(.top, 28)
                .padding(.bottom, 20)

                // A flow has no panel header and no page foot, so the switch that lives in a
                // page's foot sits in the flow's free corner: the one the close control does
                // not take.
                FlowThemeButton { store.toggleTheme() }
                    .padding(.top, 16)
                    .padding(.leading, 16)
            }

            FlowCloseButton { closeFlow() }
                .padding(.top, 16)
                .padding(.trailing, 16)
        }
        .frame(maxWidth: .infinity)
        // Page two is a third taller than page one: the catalogue is a list you scroll and
        // the card's accounts are a short set you switch, so the same window would have left
        // a third of the second page empty under four rows.
        .frame(height: Self.flowHeight(step))
        // The flow opens onto what the gateway already holds. It used to open onto the seed,
        // which is empty on a real install, so an account connected in an earlier run was
        // invisible here and its provider was still offered as something to add. On the
        // shell, not a zero-size view: a task on a view with no area never runs.
        .task { await refreshFlowConnections() }
    }

    /// The flow's height per page.
    ///
    /// The first page is the provider list, and 516 was measured against a list that then grew:
    /// it cut the fifth row in half and hid the rest under the fold, which reads as a broken
    /// list rather than as a list that scrolls. 640 fits seven whole rows, which is the point
    /// where the fold lands between rows instead of through one. The card step is a catalogue
    /// plus the card's accounts, so it keeps its extra third; the last page is the three plates,
    /// which are shorter than the list and keep a little air under them.
    /// One height for every step of the flow.
    ///
    /// Each page used to bring its own, and the window resized between them: a first-run
    /// window that is 640 tall on the list, 688 on the card and 340 on the last page reads
    /// as three windows, and the last one only ever looked right if it happened to be
    /// reached first, because a popover does not shrink to a shorter page. The tallest of
    /// the three is the flow's height, and a short page spends the difference on air.
    static func flowHeight(_ step: SetupStep) -> CGFloat {
        switch step {
        case .getStarted, .newCard, .firstRequest: 688
        }
    }

    /// A model the new card may legitimately reach.
    ///
    /// The first catalogue entry is not that model: the catalogue is the union of every plan
    /// this app knows about, and its first rows belong to whichever provider sorted first.
    /// A snippet naming one of those fails the moment it is pasted, on a page whose whole
    /// point is that the first request works. So the model comes from a provider this machine
    /// is actually connected to, subscriptions first, because this flow just signed into one.
    /// With nothing connected to name, the snippet says `your-model` rather than guessing.
    /// The flow's own provider rows, in the shape the card draws: one choice per connection,
    /// so the card's marks are the accounts it was made from.
    private var providerChoices: [ProviderChoice] {
        store.providers.map { provider in
            let account = provider.account ?? ""
            let detail: String
            if !account.isEmpty {
                detail = account
            } else if let tail = provider.tail, !tail.isEmpty {
                detail = "key …\(tail)"
            } else {
                detail = provider.auth == "oauth" ? "Subscription" : "Per-usage"
            }
            // The slug, not the billing kind. `kind` is "subscription" or "byok", which is a fact
            // about how it is paid for and not a brand, so every mark resolved to the generic
            // one: a card holding Claude, Codex and a custom endpoint drew three identical
            // bars and looked like a card from another install.
            return ProviderChoice(id: provider.id, label: provider.name, mark: provider.provider, detail: detail)
        }
    }

    private var firstModel: String {
        for group in [[store.providers.first { $0.kind == "subscription" }].compactMap { $0 },
                      store.providers] {
            let names = group.map { $0.name.lowercased() }
            if let line = store.catalogue.first(where: {
                !$0.isDisabled && names.contains($0.provider.lowercased())
            }) {
                return line.id
            }
        }
        return store.catalogue.first(where: { !$0.isDisabled })?.id ?? "your-model"
    }

    /// Beginning a flow begins a card. The page that hands one over must not hand over the one
    /// from an earlier run, and Create card must be able to make the next one.
    private func beginFlow(_ first: SetupStep) {
        minted = nil
        creating = false
        step = first
    }

    /// Moves to a page and, when the preference is on, parks it at its content in the same
    /// state change that swaps the page. Setting the target later let the top of the page
    /// draw for a frame first, which read as a flash on every move.
    private func select(_ next: Tab) {
        tab = next
        scrollTarget = store.scrollUpForTools
            ? PageScrollAnchor.content(for: next)
            : nil
    }

    /// Leaving the flow returns to the page you would have gone to anyway: Utility, where the
    /// new card's budget lives. Cards themselves stay one click away in the nav.
    private func closeFlow() {
        step = nil
        select(flowReturn)
    }

    /// A card written to the gateway from the Cards page. The gateway mints the token, and the
    /// record it hands back is the one the page draws: a key that is only in the panel routes
    /// nothing.
    private func writeCard(_ draft: CardRecord) async -> CardRecord {
        // The card's provider selection is written with it. It used to be drawn and dropped,
        // so a card made in the editor reached nothing: the token was valid and every model
        // came back refused, because the gateway had no provider list to scope it to.
        let written = await gateway.addCard(
            name: draft.name, token: draft.key, providerIDs: draft.providers
        )
        guard let written else { return draft }
        return CardRecord(
            id: written.id,
            name: written.name,
            key: written.token,
            providers: draft.providers,
            traces: draft.traces
        )
    }

    /// A card's key, replaced: the new key is written as its own card and the old one is
    /// removed, because the gateway has no route that changes a token in place. An agent
    /// holding the old key stops working the moment this returns, which is what rotating is
    /// for.
    private func rotateCard(_ card: CardRecord) async -> CardRecord {
        let fresh = CardsModel.newKey()
        guard let written = await gateway.addCard(
            name: card.name, token: fresh, providerIDs: card.providers
        ) else {
            return card
        }
        if let old = (gateway.settings.cards ?? []).first(where: { $0.id == card.id }) {
            await gateway.removeCard(old)
        }
        return CardRecord(
            id: written.id,
            name: card.name,
            key: written.token,
            providers: card.providers,
            traces: card.traces
        )
    }

    /// Page two's one verb. The card is minted here and added to the same store the Cards page
    /// reads, so it is there the moment the flow closes rather than after a reload.
    /// Mint the card, then hand over its key.
    ///
    /// The card is written to the gateway's document *before* the page that shows it, because
    /// the page's whole promise is that the key works: a token that lives only in the panel
    /// routes nothing, and the first request under it would come back 401. The write restarts
    /// the child, which is why the button wears a spinner.
    private func createCard() {
        // One card per run of the flow. The button is live again the instant the write
        // returns, so a second press landed after the flow had already moved on and minted a
        // second card from the same page.
        guard minted == nil, let draft = onboarding.makeCard(), !creating else { return }
        creating = true
        Task {
            // The providers are the point of the card: a key that names no provider routes
            // nothing, and the Cards page then showed a card with none of the accounts the
            // flow had just collected. The panel's copy of `draft.providers` used to be the
            // only place they survived, so they vanished the moment the card was re-read.
            // Passed as slugs because that is what the flow collects; `addCard` resolves them
            // against the gateway's connections before it writes.
            let card = await gateway.addCard(
                name: draft.name, token: draft.key, providerSlugs: draft.providers
            )
            // A gateway that could not be written still gets the panel's copy of the card: the
            // flow should not dead-end on a file permission, and the page says what to do.
            // The providers come back from the write, not from the draft: `addCard` resolved
            // the flow's slugs into connection ids, and the ids are what scopes the card. The
            // draft's slugs in this slot drew a card the page could not match to anything.
            let record = CardRecord(
                id: card?.id ?? draft.id,
                name: draft.name,
                key: card?.token ?? draft.key,
                providers: card?.providers ?? draft.providers,
                traces: []
            )
            cards.add(record)
            minted = record
            creating = false
            step = .firstRequest
        }
    }

    /// The card that has just been described, for a capture that never pressed Create card.
    /// Unreachable in the running app: `createCard` writes `minted` before it opens the page.
    private var previewCard: CardRecord {
        CardRecord(
            id: "capture",
            name: onboarding.cardName,
            key: CardsModel.newKey(),
            providers: [],
            traces: []
        )
    }

    /// Leaving the last page puts the reader on the card they just minted, which is where its
    /// limit and its providers are.
    private func finishFlow() {
        step = nil
        select(.cards)
        if let minted { cards.revealID = minted.id }
    }


    /// Nothing at all.
    ///
    /// `NSPopover` already draws its own vibrant material behind the content view —
    /// that is the material the arrow is cut from. Painting a fill here (black, or
    /// even a second `NSVisualEffectView`) stacks a second layer on top of it,
    /// which is why the panel read darker than its own arrow. Leaving the content
    /// transparent lets the popover's material *be* the background, so body and
    /// arrow match by construction instead of by matching alpha values.
    private var panelBackground: some View {
        ZStack {
            if theme == .dark {
                // Opaque. The panel's claim to "dark" was white text on the popover's
                // translucent material, which over a bright desktop is a pale sheet
                // with white text on it — legible where the wallpaper is dark and not
                // otherwise. This is a surface, so the desktop is not part of the panel
                // at all: top edge a little lighter, floor a little deeper, nothing
                // behind it.
                //
                // Lifted three steps from where it started. The first version read as a
                // hole rather than a surface: white on near-black is technically contrast,
                // but a panel that dark makes the muted greys disappear and the whole page
                // look unlit. Dark here means "quiet", not "unpowered".
                LinearGradient(
                    stops: [
                        .init(color: Color(hex: 0x24252B), location: 0.00),
                        .init(color: Color(hex: 0x1F2025), location: 0.55),
                        .init(color: Color(hex: 0x1A1B1F), location: 1.00),
                    ],
                    startPoint: .top, endPoint: .bottom
                )
            } else if theme == .light {
                // Opaque, like dark. It used to be a white *wash* over the material, which
                // is translucent by definition: over a coloured wallpaper the panel came
                // out lavender, and over a busy one it would have been unreadable. A light
                // theme means a white surface, not a white film.
                LinearGradient(
                    stops: [
                        .init(color: Color(hex: 0xFFFFFF), location: 0.00),
                        .init(color: Color(hex: 0xFAFAFB), location: 0.55),
                        .init(color: Color(hex: 0xF4F4F6), location: 1.00),
                    ],
                    startPoint: .top, endPoint: .bottom
                )
            } else {
                // Nothing at all, which is how this started and how AppKit does it.
                //
                // `NSPopover` already draws its own vibrant material behind the content
                // view — that is the material the arrow is cut from. Every wash painted on
                // top of it is a second layer over vibrancy: a film that flattens the
                // desktop's colour into grey, and makes the body disagree with its own
                // arrow. Transparent lets the material *be* the background, so glass is
                // glass and the panel matches its arrow by construction.
                Color.clear
            }
        }
    }

    // MARK: Header

    private var rows: [UsageStore.CatalogueLine] { store.catalogueRows }

    private var header: some View {
        HStack(spacing: 5) {
            Text(title)
                .font(.system(size: 16, weight: .semibold))
                // Two points of its own: the title sits on the panel's 10pt gutter, which is
                // where a control starts, and a heading needs to look set in the page rather
                // than flush against its edge. The spacer beside it absorbs the shift, so the
                // icon strip does not move.
                .padding(.leading, 2)
                .foregroundStyle(Passy.ink(theme))
                // Never compress the title: with the range control beside it, "Tracing"
                // was squeezing down to "Tr a…" — the control won space from the one
                // label that names the whole panel.
                .lineLimit(1)
                .layoutPriority(2)

            // The catalogue count, beside the heading it describes. It wears the page's own
            // type at the heading's own size, not the monospaced number the wait states use:
            // a count is part of the title, and mono digits made it read as an instrument
            // bolted to a page. The eye and its second number are gone: the vision filter
            // already has a control in the row below, and two of them counted the list twice.
            if tab == .models, modelsTotal > 0 || !store.catalogue.isEmpty {
                let total = modelsTotal > 0 ? modelsTotal : store.catalogueModels
                Text(modelsVisible < total ? "\(modelsVisible) of \(total)" : "\(total)")
                    .font(.system(size: 12))
                    .foregroundStyle(Passy.muted(theme))
                    .lineLimit(1)
                    .fixedSize()
                    .help("\(total) models")
                    .padding(.leading, 1)


            }

            Spacer(minLength: 4)

            // The strip and the refresh arrow are one control group, so they sit on the
            // strip's own 2pt step. They were two siblings of the header's wider spacing,
            // which left a gap before the arrow that read as a missing seventh tab.
            HStack(spacing: 2) {
                navIcons

            // Refresh closes the row. The appearance switch used to sit beside it; it is
            // pinned to the panel's bottom-left corner now, where a window's own setting
            // belongs, which also returns this row to one control per page — the same shape
            // as the design's.
            //
            // It led the row for a while, on the argument that reading order is title
            // first and the action on the title belongs before it. In practice the title
            // then had an arrow between it and the panel's edge, and the controls that
            // touch the whole panel — appearance, refresh — were split across the row.
            // Both are "this window" actions, so they sit together at the end of it.
            //
            // It spins while a refresh is in flight rather than only dimming. Dimming
            // alone said "something is happening" without saying what, and at 25pt an
            // opacity change is easy to miss entirely; a turning arrow is the one motion
            // in the panel, so it reads immediately.
                HeaderIcon(
                    symbol: "arrow.clockwise",
                    label: "Refresh",
                    glyph: 16,
                    spinning: store.isRefreshing
                ) {
                    Task { await store.refresh() }
                }
                .disabled(store.isRefreshing)
            }
        }
        .padding(.horizontal, PageRowMetrics.gutter)
        // Tall enough for the 25pt hit boxes with room to breathe, and no taller. 36
        // keeps 5.5pt above and below the icons; 48 spent 11.5pt a side on nothing.
        .frame(height: 36)
    }

    /// The panel's own title. Distinct from `Tab.label`: the first tab is "Utility"
    /// in the header but "Active" as a nav item, which is the name of the view.
    private var title: String {
        switch tab {
        case .active: "Utility"
        case .models: "Models"
        case .tracing: "Usage"
        case .providers: "Connections"
        case .cards: "Cards"
        case .gateway: "Settings"
        }
    }

    /// Navigation in the header rather than a labelled bar along the bottom.
    ///
    /// The bottom bar cost ~52pt of vertical space in a popover whose content is the
    /// whole point, and the labels were never the useful part of it — the icon plus
    /// its tooltip identifies a five-item set fine. The selected item is marked by a
    /// filled tile rather than by weight, so the strip reads as one control at this
    /// size instead of five words.
    /// The floor of the panel: the appearance switch on the left, the way out on the right.
    ///
    /// One button wearing **the mode you are in** — a sun in light, a moon in dark — so the
    /// icon says which side you are on without a label repeating it; the press flips to the
    /// other one, and the help text names the destination, which is what a button that acts
    /// should say.
    ///
    /// Quit belongs here rather than in the App card: ending the app is not a setting, and a
    /// power glyph in a row of card controls read as one of them — a control you press to
    /// change something. On the floor it sits where a window's own controls sit, in the
    /// corner the theme switch already made the shape of.
    private var appearanceFoot: some View {
        HStack(spacing: 0) {
            Button {
                store.toggleTheme()
            } label: {
                PageGlyph(symbol: appearanceGlyph, size: 14, weight: .medium)
                .foregroundStyle(PageStyle.ink(store.theme))
                .frame(width: 26, height: 26)
                .background(
                    PageStyle.fill(store.theme),
                    in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                )
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            // The icon shows the mode you are *in*; the help names where the press goes,
            // because a button's label describes what it does.
            .help("Switch to \(store.theme.next.label.lowercased()) appearance")

            Spacer(minLength: 0)

            Button {
                NSApp.terminate(nil)
            } label: {
                PageGlyph(symbol: "power", size: 14, weight: .medium)
                    .foregroundStyle(PageStyle.ink(store.theme))
                    .frame(width: 26, height: 26)
                    .background(
                        PageStyle.fill(store.theme),
                        in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                    )
                    .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help("Quit Passy Mi")
            .accessibilityLabel("Quit Passy Mi")
        }
        .padding(.horizontal, PageRowMetrics.gutter)
        .padding(.top, 2)
        .padding(.bottom, 12)
    }

    /// One glyph per appearance, in the outline weight the rest of this row uses.
    private var appearanceGlyph: String {
        switch store.theme {
        case .dark: "moon"
        case .glass: "drop"
        case .light: "sun.max"
        }
    }

    private var navIcons: some View {
        HStack(spacing: 2) {
            ForEach(Tab.allCases) { item in
                HeaderIcon(
                    symbol: item.symbol,
                    label: item.label,
                    selected: item == tab,
                    previewHover: item == initialHoverTab
                ) {
                    select(item)
                }
            }
        }
    }

    // MARK: Content

    @ViewBuilder
    private var content: some View {
        switch tab {
        case .active:
            UtilityScreen(
                hasProviders: !(gateway.settings.providers ?? []).isEmpty,
                onOpenConnections: { select(.providers) },
                query: utilityQuery ?? "",
                contributions: Sample.enabled ? nil : { store.utilityContributions(in: $0) },
                rows: Sample.enabled ? nil : { store.utilityRows(in: $0) },
                open: utilityOpen,
                cut: utilityCut,
                // The chip the app was left at, unless a capture asked for another one.
                range: utilityRange ?? store.usageRange.rawValue,
                onRange: { store.usageRange = $0 },
                arranging: utilityArranging,
                hovered: utilityHover,
                drag: utilityDrag,
                tip: utilityTip,
                cap: utilityCap,
                card: utilityCard,
                model: utilityModel
            )
        // The Models page can send you to Connections when it is empty, so the tab it opens is
        // the panel's own state rather than a second navigation of its own.
        case .models:
            ModelsScreen(
                onOpenConnections: { select(.providers) },
                api: connectionsAPI,
                cards: gateway.settings.cards ?? [],
                providers: gateway.settings.providers ?? [],
                gatewayURL: gateway.endpointURL(),
                // The page's eye is the store's filter, not a second private one: the count
                // in the header reads the store, so a private flag left the header claiming
                // the whole catalogue while the list showed eight vision models.
                vision: Binding(
                    get: { store.visionOnly },
                    set: { store.visionOnly = $0 }
                ),
                initialQuery: modelsQuery,
                onCounts: { visible, total in
                    modelsVisible = visible
                    modelsTotal = total
                }
            )
        case .tracing:
            UsageScreen(
                onOpenCards: { select(.cards) },
                query: usageQuery ?? "",
                // Nil when the capture did not ask for one, so the page opens at the range
                // the app was left at rather than at today.
                range: usageRange.flatMap(UsageRange.init(rawValue:)) ?? store.usageRange,
                onRange: { store.usageRange = $0 },
                pageNote: store.activityTruncated
                    ? "Newest \(store.activity.count) of \(store.activityTotal) requests"
                    : nil,
                open: usageOpen ?? initialOpenTrace,
                tip: usageTip,
                card: usageCard,
                model: usageModel,
                rows: { store.usageRows },
                cards: store.usageCards,
                connectedProviders: (gateway.settings.providers ?? []).map {
                    UsagePalette.providerName($0.kind)
                }
            )
        case .providers:
            ConnectionsScreen(
                shelf: shelf,
                open: initialConnectionOpen ?? initialOpenProvider,
                query: initialConnectionQuery,
                adding: initialConnectionAdding,
                prompt: initialConnectionPrompt,
                device: initialConnectionDevice,
                seeds: initialConnectionSeeds,
                api: { connectionsAPI },
                apiID: gateway.port,
                // A connection made here changes the document every other page reads, so
                // the card editor's provider list and the models page catch up without a
                // relaunch.
                onChanged: { Task { await reloadAfterConnect() } }
            )
        case .cards:
            // `+` opens an empty card in place; the flow's second page is for a first install
            // with nothing to edit yet. Saving writes through the gateway, so the token it
            // shows is one the gateway will accept.
            CardsScreen(
                model: cards,
                hasProviders: !(gateway.settings.providers ?? []).isEmpty,
                onCreate: { draft in await writeCard(draft) },
                onRotateCard: { card in await rotateCard(card) },
                onOpenConnections: {
                    shelf = .subscriptions
                    select(.providers)
                },
                onOpenTraces: {
                    shelf = .traces
                    select(.providers)
                }
            )
        case .gateway:
            SettingsScreen(
                gateway: gateway,
                api: connectionsAPI,
                scrollUpForTools: Binding(
                    get: { store.scrollUpForTools },
                    set: { store.scrollUpForTools = $0 }
                ),
                onNewKey: {
                    // The key step of onboarding, which is the same page the flow reaches
                    // through Continue: one component, entered twice.
                    flowReturn = .gateway
                    beginFlow(.newCard)
                },
                onStartSetup: { flowReturn = .active; beginFlow(.getStarted) }
            )
        }
    }
}

/// The flow's two pages, in order.
enum SetupStep: String, CaseIterable {
    case getStarted = "getstarted"
    case newCard = "newcard"
    /// The card exists: hand over the key, the address and a first request.
    case firstRequest = "request"
}

/// Every state of the flow that a still frame cannot produce, in one value.
///
/// A capture cannot wait 1.1 seconds for a spinner, open a row, type a search or switch a
/// provider off, so each of those has a flag instead of a description. Empty means "the flow
/// as it opens", which is the state worth checking first.
struct SetupArgs: Equatable {
    /// Absent means no flow at all: the panel opens on its pages.
    var page: String?
    var query: String?
    var open: String?
    var done: Set<String> = []
    var installing: Set<String> = []
    var cardName: String?
    var off: Set<String> = []
    var hover: String?

    var step: SetupStep? {
        page.flatMap(SetupStep.init(rawValue:))
    }

    var isEmpty: Bool { self == SetupArgs() }
}

/// Shared banner for a tab with nothing to show yet.
struct Notice: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var detail: String
    var actionLabel: String?
    var action: (() -> Void)?

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Text(title)
                .font(.system(size: 13, weight: .medium))
                .foregroundStyle(Passy.ink(theme))
            Text(detail)
                .font(Passy.mono(10))
                .foregroundStyle(Passy.muted(theme))
                .fixedSize(horizontal: false, vertical: true)
            if let actionLabel, let action {
                TextAction(title: actionLabel, action: action)
                    .padding(.top, 2)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        // 24pt top and bottom put a two-line notice in the middle of a field of empty
        // space — on Models it sat 24pt under the search field it belongs to. A notice
        // is a sentence about the list, not a section of its own.
        .padding(.vertical, 12)
    }
}
