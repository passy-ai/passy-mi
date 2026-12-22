import AppKit
import SwiftUI

/// Models: what this install is allowed to route to, one row per model.
///
/// Ported from `docs/models.md` and `ModelsScreen` in `components/PassyBar.tsx`. The page is
/// a **table, not a set of cards** — a filter row, then a flat divided list — because one row
/// is one model and the only question is whether it is on. Sections would imply groups the
/// data does not have, and a card per row would put 14 boxes where a hairline does the job.
///
/// The row answers, in this order: what it is called, what a million tokens cost each way,
/// how much fits, whether it takes images, and whose credential pays for it. Everything after
/// the name is muted and 10pt: the list is scanned for a *name*, and the figures exist to be
/// compared once the eye has found it.
///
/// The switches are real here in the sense that matters for this page — they persist, and an
/// off model stays in place at 45% rather than disappearing. Making an off model *refuse at
/// request time* is the gateway's work (`docs/models.md` §7.1): `ModelsModel.off` is the
/// list the proxy will consult, and until it does, this page is a view of a setting that is
/// waiting for its reader.
struct ModelsScreen: View {
    @Environment(\.passyTheme) private var theme
    /// Where a page with nothing on it sends you: the row that connects a provider is one tab
    /// over, and a sentence that names a destination should also be a way there.
    var onOpenConnections: () -> Void = {}
    /// The gateway, when there is one. Without it the page draws the design's own catalogue,
    /// which is what every screenshot in this repo was taken against.
    var api: PassyClient?
    /// The live cards and connections, so a row can tell which card routes it and copy that
    /// card's key, and the one gateway URL an agent is handed.
    var cards: [GatewaySettings.Card] = []
    var providers: [GatewaySettings.Provider] = []
    var gatewayURL: String? = nil
    /// The panel's own vision toggle, shared with the eye beside the page count. Without it
    /// this page would keep a second copy of one filter, and the eye in the header would look
    /// broken because it flipped the other one.
    var vision: Binding<Bool>?

    @State private var model = ModelsModel.seeded()
    @State private var loading = false
    @State private var query = ""
    /// A capture can fill the search field, which is otherwise a filter only a keystroke can
    /// reach: `--models-search codex` is how a row far down a hundred-model list is photographed.
    var initialQuery: String = ""
    var onCounts: ((Int, Int) -> Void)? = nil
    @State private var seededQuery = false
    @State private var cardSel: Set<String> = []
    @State private var providerSel: Set<String> = []
    @State private var localVisionOnly = false

    private var visionOnly: Bool { vision?.wrappedValue ?? localVisionOnly }
    private var visionOn: Binding<Bool> {
        vision ?? Binding(get: { localVisionOnly }, set: { localVisionOnly = $0 })
    }
    @FocusState private var searchFocused: Bool

    /// Counted from what is on screen, so a filter that leaves one row cannot still claim
    /// the whole catalogue above it.
    private var rows: [ModelRow] {
        let needle = query.trimmingCharacters(in: .whitespaces).lowercased()
        return model.rows.filter { row in
            (cardSel.isEmpty || !cardSel.isDisjoint(with: Set(routingCardNames(for: row))))
                && (providerSel.isEmpty
                    || !providerSel.isDisjoint(with: Set(row.providers ?? [row.providerLabel])))
                && (!visionOnly || (row.spec?.vision ?? false))
                // Wider than the prototype, which matched the name and nothing else: a list
                // whose rows plainly say "OpenAI" and "you@example.com" has to answer for the
                // words it prints (§7.3).
                && (needle.isEmpty
                    || row.searchText.contains(needle)
                    || routingCardNames(for: row).contains { $0.lowercased().contains(needle) })
        }
    }

    private func modelKey(_ id: String) -> String {
        (id.split(separator: "/").last.map(String.init) ?? id).lowercased()
    }

    private var visibleModelCount: Int {
        Set(rows.map { modelKey($0.id) }).count
    }

    private var totalModelCount: Int {
        Set(model.rows.map { modelKey($0.id) }).count
    }

    // MARK: Cards a row routes through

    /// A card that names no providers reaches every connection, and one that names providers
    /// reaches the connections serving the row. Both are how the gateway reads a card.
    private var activeCards: [GatewaySettings.Card] {
        cards.filter { $0.archived != true }
    }

    /// The connection ids behind a row. The gateway sends them with each route; a cached row
    /// from before that field existed falls back to the live connections by name.
    private func connectionIDs(for row: ModelRow) -> Set<String> {
        if let ids = row.connectionIDs, !ids.isEmpty { return Set(ids) }
        let names = row.providers ?? [row.providerLabel]
        return Set(
            providers.filter { names.contains($0.name) || names.contains($0.id) }.map(\.id)
        )
    }

    private func routingCards(for row: ModelRow) -> [GatewaySettings.Card] {
        let ids = connectionIDs(for: row)
        return activeCards.filter { card in
            let scoped = card.providers ?? []
            return scoped.isEmpty || !ids.isDisjoint(with: Set(scoped))
        }
    }

    private func routingCardNames(for row: ModelRow) -> [String] {
        let names = routingCards(for: row).map(\.name)
        return names.isEmpty ? ["Unassigned"] : names
    }

    /// Every active card, plus the bucket for a model no card routes.
    private var cardOptions: [String] {
        var options: [String] = []
        for card in activeCards where !options.contains(card.name) { options.append(card.name) }
        if model.rows.contains(where: { routingCards(for: $0).isEmpty }) {
            options.append("Unassigned")
        }
        return options
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
            filterRow.liftsOpenChipMenu()

            VStack(alignment: .leading, spacing: 0) {
                if rows.isEmpty, loading {
                    Text("Loading models…")
                        .font(.system(size: 11))
                        .foregroundStyle(PageStyle.muted(theme))
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 24)
                } else if rows.isEmpty {
                    if model.rows.isEmpty {
                        // Short, and the destination is a link rather than a sentence about the
                        // destination: models appear when a provider is connected, and that
                        // happens on Connections.
                        HStack(spacing: 4) {
                            Text("No models. Add a provider on")
                            Button("Connections") { onOpenConnections() }
                                .buttonStyle(.plain)
                                .foregroundStyle(PageStyle.ink(theme).opacity(0.85))
                                .underline()
                                .help("Open Connections")
                        }
                        .font(.system(size: 11))
                        .foregroundStyle(PageStyle.muted(theme))
                        .frame(maxWidth: .infinity)
                        .padding(.vertical, 24)
                    } else {
                        Text("No models match these filters.")
                            .font(.system(size: 11))
                            .foregroundStyle(PageStyle.muted(theme))
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 24)
                    }
                } else {
                    list
                }
            }
            .id(PageScrollAnchor.content(for: .models))
        }
        .scrollTargetLayout()
        .task {
            if !seededQuery, !initialQuery.isEmpty {
                query = initialQuery
                seededQuery = true
            }
            // What the gateway answered last time, drawn before the request: the catalogue is
            // the gateway's, but the page should not be blank while it asks.
            model.loadCache()
            guard let api else { return }
            // Already holding a catalogue that cannot have changed since it was read. This is
            // what makes reopening the page instant instead of one round trip of 457 models.
            guard !DataPolicy.isFresh(model.loadedAt) else { return }
            // The list is empty until the gateway answers, and an empty list used to say
            // "No models. Add a provider on Connections" -- a page telling you to connect a
            // provider it had 116 models for.
            loading = model.rows.isEmpty
            await model.load(api)
            loading = false
        }
        .onChange(of: visibleModelCount, initial: true) { _, count in
            onCounts?(count, totalModelCount)
        }
        .onChange(of: totalModelCount) { _, _ in
            onCounts?(visibleModelCount, totalModelCount)
        }
    }

    // MARK: Filters

    /// What the Provider menu offers: every connection in the catalogue, plus the ones that
    /// answered with nothing, because a failure is a property of a connection and the menu is
    /// the page's list of connections.
    private var providerOptions: [String] {
        let failed = model.missing.map(\.name)
        guard !failed.isEmpty else { return model.providerLabels }
        return Array(Set(model.providerLabels).union(failed)).sorted()
    }

    /// Why a connection is in that list without a single model behind it.
    private var alerts: [String: String] {
        model.missing.reduce(into: [:]) { out, item in out[item.name] = item.explanation }
    }

    private var filterRow: some View {
        HStack(spacing: 6) {
            PageSearchField(text: $query, placeholder: "Search models", width: PageSearchField.listWidth)

            PageFilterChip(label: "Card", values: cardSel, options: cardOptions) {
                cardSel = $0
            }
            // A connection that answered with nothing is still a connection, so it belongs
            // in the list of connections rather than on a line of its own above the models.
            // The rejected key used to print there, which meant a permanent sentence about one
            // provider sat on top of the whole catalogue. It reads as an option now, flagged
            // where the tick would be, and it says why.
            PageFilterChip(
                label: "Provider",
                values: providerSel,
                options: providerOptions,
                alerts: alerts
            ) {
                providerSel = $0
            }

            // A filter, not a third chip: the glyph is the word, and this row has no space
            // to say "Vision" twice. The panel's own icon button, so the eye here is the same
            // eye, at the same weight and in the same tile, as the ones on Cards.
            PageIconButton(
                symbol: "eye",
                help: "Only models that take images",
                tint: visionOn.wrappedValue ? PageStyle.ink(theme) : nil,
                size: 13,
                side: PageRowMetrics.control
            ) {
                visionOn.wrappedValue.toggle()
            }

            // Nothing on the right: the row is a set of filters, and a bare count there
            // read as another control. The count lives in the list's own heading.
            Spacer(minLength: 0)
        }
    }

    // MARK: List

    private var list: some View {
        // Lazy: a catalogue is five hundred rows, and only the visible ones need a body.
        LazyVStack(spacing: 0) {
            ForEach(Array(rows.enumerated()), id: \.element.rowID) { index, row in
                ModelLine(
                    row: row,
                    on: model.isOn(row.id),
                    keyCards: routingCards(for: row),
                    preferredCardName: cardSel.count == 1 ? cardSel.first : nil,
                    gatewayURL: gatewayURL,
                    toggle: { on in
                        // Every route of the model, not just the one whose name it wears:
                        // leaving a prefixed twin switched on would keep serving a model
                        // the page says is off.
                        for id in [row.id] + (row.aliases ?? []) {
                            model.set(id, enabled: on, api: api)
                        }
                    }
                )

                // Dividers between rows only: a rule above the first row draws a box the
                // page does not have, and one below the last closes the list for no reason.
                if index < rows.count - 1 {
                    Rectangle()
                        .fill(PageStyle.rule(theme))
                        .frame(height: 1)
                }
            }
        }
    }
}

// MARK: - A row

/// One model. The mark, the name with its figures, and the switch on the first line; the
/// account underneath, starting where the row starts — under the mark, not indented with the
/// name — so the two read as one block down the left edge.
private struct ModelLine: View {
    @Environment(\.passyTheme) private var theme
    var row: ModelRow
    var on: Bool
    /// The live cards that route this model. One copies and two open a menu of names.
    var keyCards: [GatewaySettings.Card] = []
    /// The Card filter narrows the page to one card, so its key is the obvious one to copy.
    var preferredCardName: String? = nil
    var gatewayURL: String? = nil
    var toggle: (Bool) -> Void
    @State private var copied: String?

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                PageProviderMark(provider: row.mark, size: PageRowMetrics.mark)
                    // One pixel down, so the mark's optical centre meets the name's cap
                    // height rather than the line box it sits in.
                    .padding(.top, 1)

                HStack(spacing: 6) {
                    Text(row.id)
                        .font(.system(size: PageRowMetrics.name))
                        .foregroundStyle(PageStyle.ink(theme))
                        .lineLimit(1)
                        .truncationMode(.middle)

                    // Up for what you send, down for what comes back. Two separate spans so
                    // the arrow can sit 3pt from its figure while the pairs stay 6pt apart —
                    // and pulled 2pt left, which attaches the prices to the name they describe.
                    //
                    // Every row shows both figures, zero included: a plan's models cost nothing
                    // per token, and a model whose rate nobody publishes has no figure to show.
                    // A column where the numbers sometimes vanish reads as a broken row.
                    HStack(spacing: 6) {
                        price("arrow.up", row.spec?.input ?? 0, unit: "input")
                        price("arrow.down", row.spec?.output ?? 0, unit: "output")
                    }
                    .padding(.leading, -2)

                    // Nothing to say is not a zero. A provider that does not publish its window
                    // was drawing "0" beside the price, which reads as a window of zero tokens.
                    if let spec = row.spec, spec.context > 0 {
                        Text(ModelsModel.kfmt(spec.context))
                            .font(.system(size: 10))
                            .monospacedDigit()
                            .foregroundStyle(PageStyle.muted(theme))
                            .help("\(spec.context) token context window")
                    }

                    if row.spec?.vision == true {
                        PageGlyph(symbol: "eye", size: 11, weight: .regular)
                            .foregroundStyle(PageStyle.muted(theme))
                            .help("Takes images")
                    }
                }
                .lineLimit(1)

                Spacer(minLength: 6)

                // The id is what an agent has to type, so the page hands it over rather than
                // asking anyone to select a truncated name off a row that may have shortened it.
                PageMiniButton(symbol: "doc.on.doc", help: "Copy \(row.qualifiedID)") {
                    NSPasteboard.general.clearContents()
                    NSPasteboard.general.setString(row.qualifiedID, forType: .string)
                }

                PageSwitch(on: on) { toggle($0) }
                    .help(on ? "Route to \(row.id)" : "Not routed. Click to allow.")
            }

            // The account is a second line of the same row, not a second row: close enough
            // to belong to the name above it, far enough to be read on its own. The link and
            // copy sit immediately after it on the left, quiet until hovered, so the one page
            // also copies the gateway URL and the key of the card that routes this model.
            // Both use the same copy glyph as the model id above, rather than a key of their
            // own: the account line is about copying things, not about what they are called.
            HStack(spacing: 2) {
                Text(row.account)
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .lineLimit(1)

                if gatewayURL != nil {
                    RowCopyButton(
                        symbol: copied == "link" ? "checkmark" : "link",
                        help: "Copy gateway URL",
                        copied: copied == "link"
                    ) {
                        copyGatewayURL()
                    }
                }

                if !keyCards.isEmpty {
                    RowCopyButton(
                        symbol: copied == "key" ? "checkmark" : "creditcard",
                        help: keyHelp,
                        copied: copied == "key",
                        disclosure: keyCards.count > 1
                    ) {
                        if let directCard {
                            copyCard(directCard)
                        } else {
                            showCardKeyMenu()
                        }
                    }
                }
            }
            .padding(.top, 3)
        }
        // Dim, and nothing else: the row does not reorder, recede or gain a strikethrough —
        // a list you scan loses your place if touching a row moves it.
        .opacity(on ? 1 : 0.45)
        .padding(.vertical, 8)
        .frame(minHeight: 51, alignment: .leading)
        .contentShape(Rectangle())
    }

    /// The card the key icon copies without asking: the one-card filter when it names this
    /// row, otherwise the only card on the row. Two unfiltered cards ask through a menu.
    private var directCard: GatewaySettings.Card? {
        if let preferredCardName,
           let match = keyCards.first(where: { $0.name == preferredCardName }) {
            return match
        }
        return keyCards.count == 1 ? keyCards[0] : nil
    }

    private var keyHelp: String {
        guard let directCard else { return "Copy card key" }
        return "Copy \(directCard.name) key"
    }

    private func copyGatewayURL() {
        guard let gatewayURL else { return }
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(gatewayURL, forType: .string)
        markCopied("link")
    }

    private func copyCard(_ card: GatewaySettings.Card) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(card.token, forType: .string)
        markCopied("key")
    }

    private func markCopied(_ symbol: String) {
        copied = symbol
        Task {
            try? await Task.sleep(nanoseconds: 1_400_000_000)
            if copied == symbol { copied = nil }
        }
    }

    /// More than one card routes this row, so the key icon opens their names instead of
    /// guessing: a copied key has to be the one that reaches this model, not just some card.
    private func showCardKeyMenu() {
        let menu = NSMenu()
        let target = RowCardMenuTarget(cards: keyCards) { card in copyCard(card) }
        for (index, card) in keyCards.enumerated() {
            let item = NSMenuItem(
                title: card.name.isEmpty ? "Unnamed card" : card.name,
                action: #selector(RowCardMenuTarget.pick(_:)),
                keyEquivalent: ""
            )
            item.target = target
            item.representedObject = index
            menu.addItem(item)
        }
        menu.popUp(positioning: nil, at: NSEvent.mouseLocation, in: nil)
    }

    private func price(_ symbol: String, _ amount: Double, unit: String) -> some View {
        let value = ModelsModel.perM(amount)
        return HStack(spacing: 0) {
            // The arrow is a 9pt symbol in a 9pt box, so its own side bearing was already
            // most of the gap; a stack spacing on top of that pushed the figure away from
            // the arrow that labels it.
            PageGlyph(symbol: symbol, size: 9, weight: .bold)
                .frame(width: 8)
            Text(value)
                .monospacedDigit()
                .padding(.leading, 1)
        }
        .font(.system(size: 10))
        .foregroundStyle(PageStyle.muted(theme))
        .help("\(value) per million \(unit) tokens")
    }
}

/// The quiet copy icon on a model's account line: the theme's muted ink until hovered, then
/// the theme's own ink and a tile. It is the same grammar as the copy beside the model name,
/// one size smaller, so the row's two lines do not compete.
private struct RowCopyButton: View {
    @Environment(\.passyTheme) private var theme
    var symbol: String
    var help: String
    var copied: Bool
    var disclosure = false
    var action: () -> Void
    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            HStack(spacing: 2.5) {
                PageGlyph(symbol: symbol, size: symbol == "checkmark" ? 10 : 11, weight: .semibold)
                if disclosure && !copied {
                    PageGlyph(symbol: "chevron.down", size: 8.5, weight: .semibold)
                }
            }
                .foregroundStyle(
                    copied
                        ? PageStyle.green(theme)
                        : hovering ? PageStyle.ink(theme) : PageStyle.muted(theme).opacity(0.7)
                )
                .frame(width: disclosure && !copied ? 29 : 18, height: 18)
                .background(
                    hovering ? PageStyle.fill(theme) : .clear,
                    in: RoundedRectangle(cornerRadius: 5, style: .continuous)
                )
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .help(help)
    }
}

/// The target for the card-name menu the key icon opens on a row routed by more than one
/// card. A menu item needs an object to send to, and a view is a value.
private final class RowCardMenuTarget: NSObject {
    private let cards: [GatewaySettings.Card]
    private let onPick: (GatewaySettings.Card) -> Void

    init(cards: [GatewaySettings.Card], onPick: @escaping (GatewaySettings.Card) -> Void) {
        self.cards = cards
        self.onPick = onPick
    }

    @objc func pick(_ sender: NSMenuItem) {
        guard let index = sender.representedObject as? Int,
              cards.indices.contains(index) else { return }
        onPick(cards[index])
    }
}

// MARK: - Model

/// One row of the catalogue.
struct ModelRow: Identifiable, Equatable, Codable {
    /// The model id: what an agent names in a request.
    var id: String
    /// What makes this row unique in a list: the connection and the id together. The bare id
    /// is not unique, because several connections can serve one model name.
    var listingKey: String? = nil
    var rowID: String { listingKey ?? id }
    /// The provider id the mark is drawn from (`claude`, `openai`, `commandcode`, …).
    var mark: String
    /// The provider's display name, used by the filter menu — `OpenAI`, never `openai`.
    var providerLabel: String
    /// The id an agent types: the connection's alias, then the model as the upstream names it.
    ///
    /// A bare id cannot say which of two connections answered, and that ambiguity is what put a
    /// Claude model on a ChatGPT plan. The qualified form is reviewable at a glance: `passy/`
    /// in front of an id that already carries `aws-bedrock/` reads `passy/aws-bedrock/...`,
    /// which is the route, not a second vendor.
    var qualifiedID: String {
        guard let alias = connectionAlias, !alias.isEmpty else { return id }
        return alias + "/" + id
    }

    /// Every connection that serves this id, not just the one the row wears. Passy and
    /// Claude Code both answer to `claude-sonnet-4-5`, so a single label hid the second
    /// connection entirely: the filter offered no Claude Code and choosing Passy looked
    /// like the whole story.
    var providers: [String]?
    /// The connection's alias, from the connection's own name.
    var connectionAlias: String?
    /// The connection rows that serve this model. A card names connection ids, so this is
    /// what lets a row find the cards that route it.
    var connectionIDs: [String]? = nil
    /// Who pays: the plan with its account, a key's name, or the provider's own name.
    var account: String
    var spec: ModelSpec?
    /// The other ids this row stands for. A router lists one model once per route
    /// (`claude-haiku-4-5`, `aws-bedrock/claude-haiku-4-5`), and drawn literally that is the
    /// same model twice, with the same window and the same price. The row keeps the shortest
    /// id and remembers the rest, because switching it off has to switch off every route.
    var aliases: [String]? = nil
    /// True when a signed-in plan serves this model: the plan has no per-token price, so a
    /// blank beside it read as a missing figure rather than as "you already paid for this".
    var plan: Bool? = nil

    /// What the search sees: everything the row prints, which is what a person types.
    var searchText: String {
        [id, providerLabel, account].joined(separator: " ").lowercased()
    }
}

/// A model's facts that the request log cannot know: price per million tokens, window,
/// and whether it reads images. A row without an entry prints none of the three rather than
/// a made-up figure — an unknown model showing `0K` is worse than showing nothing.
struct ModelSpec: Equatable, Codable {
    var context: Int
    var vision: Bool
    var input: Double
    var output: Double
}

@Observable
final class ModelsModel {
    /// What is **off**, never what is on: an empty list means "everything", so a model added
    /// tomorrow is allowed without a write and without a migration.
    var off: Set<String>
    var rows: [ModelRow]

    /// Connections the catalogue answered without, and why.
    ///
    /// A refused key does not make the catalogue fail: it makes it shorter. A whole plan
    /// disappears from the list with nothing on the page to say so, which reads as a vendor
    /// this app does not support rather than as a connection that could not be asked.
    var missing: [MissingProvider] = []

    /// When the catalogue last answered, so opening the page again can draw it and stop.
    ///
    /// The catalogue is 457 models and roughly 130 KB. It changes when somebody connects or
    /// disconnects a provider, which is a thing they do on purpose; reading it again on every
    /// visit bought nothing and cost a round trip before the list could paint.
    var loadedAt: Date?

    init(rows: [ModelRow] = ModelsModel.catalogue, off: Set<String> = []) {
        self.rows = rows
        self.off = off
    }

    /// Persisted, because a control that resets on every launch is a demonstration of a
    /// control rather than the control itself.
    static func seeded() -> ModelsModel {
        let stored = UserDefaults.standard.stringArray(forKey: "passy.models.off") ?? []
        return ModelsModel(rows: Sample.enabled ? catalogue : [], off: Set(stored))
    }

    func isOn(_ id: String) -> Bool { !off.contains(id) }

    func set(_ id: String, enabled: Bool, api: PassyClient? = nil) {
        if enabled { off.remove(id) } else { off.insert(id) }
        UserDefaults.standard.set(Array(off).sorted(), forKey: "passy.models.off")
        // The switch is the gateway's decision, not this page's: the local set is only what
        // the row draws before the write lands.
        guard let api else { return }
        Task { _ = try? await api.setModel(id, enabled: enabled) }
    }

    /// The filter menus' options, in the order a person meets them on the page.
    var providerLabels: [String] {
        rows.reduce(into: [String]()) { list, row in
            for name in row.providers ?? [row.providerLabel] where !name.isEmpty {
                if !list.contains(name) { list.append(name) }
            }
        }
        .sorted()
    }

    // MARK: Gateway

    /// Reads the catalogue the gateway routes to. `/v1/catalogue` is the panel's view of
    /// `/v1/models`: the agent's list needs a card key, which this app does not have.
    ///
    /// A model keeps its id and the connection behind it; the figures come from the compiled
    /// capability table below, because the gateway's catalogue carries no prices. A model this
    /// table has never heard of keeps its row and shows no figures, which is better than a
    /// blank it would have to explain.
    @MainActor func load(_ api: PassyClient) async {
        guard let entries = try? await api.catalogue() else { return }
        defer { loadedAt = Date() }
        missing = await api.missing
        // Who pays for each model, by the vendor slug the catalogue names. Read beside the
        // catalogue because both are the gateway's answer: a plan's row should say which
        // plan and which account, not the connection's label for the vendor.
        var loginsBySlug: [String: String] = [:]
        if let logins = try? await api.subscriptionLogins() {
            for login in logins where login.valid {
                let account = login.account ?? ""
                guard !account.isEmpty else { continue }
                let plan = login.plan ?? ""
                loginsBySlug[login.provider] = plan.isEmpty ? account : "\(plan) (\(account))"
            }
        }
        // Keyed by the connection's own name, not the vendor slug. `provider_id` names the
        // vendor, and two custom endpoints both answer as "custom": the second one's models
        // wore the first one's name, so a row read "demo / Passy" for a connection nobody
        // had connected to that route.
        var detail: [String: String] = [:]
        var planSlugs: Set<String> = []
        var connectionIDsByName: [String: String] = [:]
        if let providers = try? await api.providers() {
            // A plan, not merely a login. Antigravity signs in with a Google account and
            // reports no plan, and calling its models "included" claimed a price somebody
            // had paid; a free preview has no per-token price either, but the two are not
            // the same statement and only one of them is ours to make.
            for provider in providers where provider.auth == "oauth" {
                // A plan somebody pays for, not the word "free": a free tier also has no
                // per-token price, and the row's own subtitle already says so. "Included" is
                // a claim about a payment, and only a paid tier makes it true.
                guard let plan = provider.plan?.trimmingCharacters(in: .whitespaces).lowercased(),
                      !plan.isEmpty, !plan.contains("free") else { continue }
                planSlugs.insert(provider.provider)
            }
            for provider in providers {
                if !provider.id.isEmpty, !provider.name.isEmpty {
                    connectionIDsByName[provider.name] = provider.id
                }
                // A plan reads as the plan and the address it belongs to — "Max
                // (you@example.com)" — because two connections of one vendor are told apart by
                // whose they are, not by the label the row was saved with.
                //
                // A key connection has neither, and used to print its own name here: the row
                // already leads with that name, so it read as two names for one route. It
                // adds nothing now.
                let account = (provider.account ?? "").trimmingCharacters(in: .whitespaces)
                let plan = (provider.plan ?? "").capitalized.trimmingCharacters(in: .whitespaces)
                if provider.auth == "oauth", let login = loginsBySlug[provider.provider], !login.isEmpty {
                    detail[provider.name] = login
                } else if !plan.isEmpty, !account.isEmpty {
                    detail[provider.name] = "\(plan) (\(account))"
                } else if !account.isEmpty {
                    detail[provider.name] = account
                }
            }
        }
        // One row per model. The route prefix is a property of how it is reached, not a
        // second model: grouped by the last path component, `google/gemini-2.5-flash`,
        // `vertex/gemini-2.5-flash` and `gemini-2.5-flash` are one row. The bare id names it
        // -- the prefixed ones are the same model behind a gateway -- and the rest are kept
        // as routes so switching the row off switches all of them.
        // Every route that declares a price, reduced to letters and digits, so a row whose own
        // id is not in the catalogue can borrow its family's published rate instead of a
        // constant written here. `gpt-oss-120b-medium` prices as `passy/gpt-oss-120b`.
        ModelsModel.published = entries.compactMap { entry in
            let input = entry.pricing?.inputPerMTok ?? 0
            let output = entry.pricing?.outputPerMTok ?? 0
            guard input > 0 || output > 0 || entry.contextLength != nil else { return nil }
            return (ModelsModel.canon(entry.id), input, output, entry.contextLength)
        }
        // One row per connection and model. Nothing is folded together here: twelve
        // connections can serve a model with the same name at twelve different prices, and
        // "Antigravity + Claude Code" in one row was a claim that those were one thing. A
        // provider is a connection, and each connection's route is its own row.
        var loadedBuilt: [ModelRow] = []
        var seenKeys = Set<String>()
        for entry in entries {
            let named = entry
            // A catalogue entry can name several connections that serve the same id. Each one
            // becomes a row of its own; an entry with none still lists once.
            let routes: [PassyClient.Model.Provider?] =
                entry.providers?.isEmpty == false ? entry.providers!.map { $0 } : [nil]
            for route in routes {
                let first = route ?? entry.providers?.first
                let slug = first?.providerId ?? entry.ownedBy?.lowercased() ?? ""
                let connection = first?.name ?? first?.providerId ?? ""
                let serving = connection.isEmpty ? [] : [connection]
                // The connection is part of the key, not the vendor alone: two custom
                // endpoints both answer `custom`, and the second one's model was dropped as
                // a duplicate of the first one's.
                let listingKey = (slug.isEmpty ? "-" : slug) + "|" + connection + "|" + named.id
                guard seenKeys.insert(listingKey).inserted else { continue }
                let accountParts = [connection, detail[connection]]
                    .compactMap { $0 }
                    .filter { !$0.isEmpty }
                let connectionIDs: [String]
                if let id = first?.connectionId, !id.isEmpty {
                    connectionIDs = [id]
                } else if let id = connectionIDsByName[connection] {
                    connectionIDs = [id]
                } else {
                    connectionIDs = []
                }
                loadedBuilt.append(ModelRow(
                    id: named.id,
                    listingKey: listingKey,
                    // A custom endpoint keeps the custom glyph whatever it is called. This
                    // resolved the connection's name through the vendor families, so a custom
                    // endpoint named "Passy" wore the preset's mark and read as a connection
                    // the app already knew. A preset wears its preset's mark; a custom
                    // endpoint wears the one that says it is yours.
                    mark: ModelsModel.mark(for: slug),
                    providerLabel: serving.isEmpty
                        ? ModelsModel.label(for: slug, fallback: entry.ownedBy)
                        : connection,
                    providers: serving,
                    connectionAlias: serving.first.map(ModelsModel.alias(for:)),
                    connectionIDs: connectionIDs.isEmpty ? nil : connectionIDs,
                    account: accountParts.reduce(into: [String]()) { parts, value in
                        if !parts.contains(value) { parts.append(value) }
                    }.joined(separator: " / "),
                    spec: ModelsModel.spec(for: entry),
                    aliases: nil,
                    plan: planSlugs.contains(slug)
                ))
            }
        }
        // The gateway is the record. A switch pressed on another machine, or before this
        // page remembered its own answer, is read back here rather than from UserDefaults.
        let switchedOff = entries.filter { $0.enabled == false }.map(\.id)
        if !switchedOff.isEmpty || entries.contains(where: { $0.enabled != nil }) {
            off = Set(switchedOff)
            UserDefaults.standard.set(Array(off).sorted(), forKey: "passy.models.off")
        }
        // Ordered by connection, then by model. Sorting by id alone scattered one
        // connection's forty rows through another's ninety, so a plan with fourteen models
        // looked as if it had none: they were all further down, below a reseller's list.
        rows = loadedBuilt.sorted { a, b in
            if a.providerLabel != b.providerLabel {
                return a.providerLabel.localizedStandardCompare(b.providerLabel) == .orderedAscending
            }
            return a.id.localizedStandardCompare(b.id) == .orderedAscending
        }
        saveCache()
    }

    // MARK: The cache

    /// The last catalogue the gateway answered with, on disk.
    ///
    /// The page used to be empty until a request finished, and the request is a hundred-model
    /// answer from a process that may still be starting: opening Models looked like opening a
    /// page with nothing on it. The cache is drawn first and replaced when the answer lands,
    /// so the page is populated in the same frame it appears and still ends up current.
    @MainActor private static var cacheURL: URL {
        GatewayController.configDir.appendingPathComponent("models-cache.json")
    }

    private struct Cached: Codable {
        var rows: [ModelRow]
        enum CodingKeys: String, CodingKey { case rows }
    }

    @MainActor func loadCache() {
        guard rows.isEmpty else { return }
        guard let data = try? Data(contentsOf: Self.cacheURL),
              let cached = try? JSONDecoder().decode(Cached.self, from: data) else { return }
        // A row written before this page listed one connection per route carries no listing
        // key. One connection can be given one from what the row already holds; a row that
        // said "Antigravity + Claude Code" cannot, because the merge destroyed which figures
        // were whose, so it is dropped and the gateway's next answer replaces it.
        rows = cached.rows.compactMap { row in
            guard row.listingKey == nil else { return row }
            guard (row.providers?.count ?? 0) <= 1 else { return nil }
            var migrated = row
            migrated.listingKey = (row.connectionAlias ?? "-") + "|" + row.id
            return migrated
        }
    }

    @MainActor private func saveCache() {
        let cached = Cached(rows: rows)
        guard let data = try? JSONEncoder().encode(cached) else { return }
        let dir = GatewayController.configDir
        try? FileManager.default.createDirectory(
            at: dir, withIntermediateDirectories: true, attributes: [.posixPermissions: 0o700]
        )
        try? data.write(to: Self.cacheURL, options: [.atomic])
        // The cache names the connections this machine has, so it is as private as the
        // settings next to it even though it carries no secret.
        try? FileManager.default.setAttributes(
            [.posixPermissions: 0o600], ofItemAtPath: Self.cacheURL.path
        )
    }

    /// The mark slug a provider id draws with. The marks are named after the plan, not the
    /// vendor: `anthropic` is `claude`, and `openai` is the same mark the Codex row uses.
    static func mark(for slug: String) -> String {
        switch slug {
        case "anthropic", "claude": "claude"
        case "openai", "codex": "openai"
        case "copilot": "copilot"
        case "moonshot", "kimi": "kimi"
        case "google", "gemini": "googlegemini"
        case "xai", "grok": "grok"
        case "zai", "glm": "glm"
        case "qwen": "qwen"
        case "opencode-zen", "opencode": "opencode"
        case "custom": "custom"
        default: slug
        }
    }

    /// The provider's display name, matching the Connections page's rows.
    /// A connection's alias: its own name, lowercased, hyphenated, and never a reserved vendor
    /// word. Two connections with the same name get the same alias here; the gateway is what
    /// refuses a duplicate, because a name this page invents cannot be the one an agent uses.
    static func alias(for name: String) -> String {
        let slug = name.lowercased()
            .split(whereSeparator: { !$0.isLetter && !$0.isNumber })
            .joined(separator: "-")
        let reserved: Set<String> = ["openai", "anthropic", "google", "gemini", "xai", "meta",
                                     "mistral", "groq", "nvidia", "deepseek", "openrouter"]
        return reserved.contains(slug) ? "" : slug
    }

    static func label(for slug: String, fallback: String?) -> String {
        if let fallback, !fallback.trimmingCharacters(in: .whitespaces).isEmpty { return fallback }
        guard !slug.isEmpty else { return "" }
        return slug.split(separator: "-")
            .map { part in part.prefix(1).uppercased() + part.dropFirst() }
            .joined(separator: " ")
    }

    /// Prices and context for a model family, per million tokens. This is the table the
    /// design drew, moved to a lookup the live catalogue can use: the gateway has no pricing
    /// and inventing one per row would put a made-up figure beside a real model id.
    static func spec(for entry: PassyClient.Model) -> ModelSpec? {
        let declared = entry.pricing
        let input = declared?.inputPerMTok ?? 0
        let output = declared?.outputPerMTok ?? 0
        // The entry's own facts first. A plan bills nothing per token and still names the
        // context window and what the model accepts, and taking the family's table for the
        // whole spec threw both away: two Codex models arrived with 272,000 tokens and image
        // input and were drawn as a row with neither.
        let context = entry.contextLength ?? publishedContext(for: entry.id) ?? 0
        let vision = entry.supportsImage
        // A route that declares zeroes declares nothing, so an unpriced route borrows the
        // family's published rate rather than reading as free. What it does not borrow is the
        // window or the modality: those it stated itself.
        if input > 0 || output > 0 {
            return ModelSpec(context: context, vision: vision, input: input, output: output)
        }
        let family = publishedSpec(for: entry.id) ?? spec(for: entry.id)
        if let family {
            return ModelSpec(
                context: context > 0 ? context : family.context,
                vision: vision || family.vision,
                input: family.input,
                output: family.output
            )
        }
        // No rate anywhere, but the provider still said how big the window is and what it
        // takes. A row with those two facts is a row that does not invent a price.
        guard context > 0 || vision else { return nil }
        return ModelSpec(context: context, vision: vision, input: 0, output: 0)
    }

    /// The published rates loaded with this page, as (canonical id, input, output, context).
    static var published: [(String, Double, Double, Int?)] = []

    static func canon(_ id: String) -> String {
        let bare = id.split(separator: "/").last.map(String.init) ?? id
        return String(bare.lowercased().filter { $0.isLetter || $0.isNumber })
    }

    /// The longest published family this id leads, and only when the family is long enough to
    /// mean something: `gpt-oss-120b` (11 characters) may answer for `gpt-oss-120b-medium`,
    /// while a short stem like `o3` may not answer for `o3-mini` and everything else.
    static func publishedSpec(for id: String) -> ModelSpec? {
        let want = canon(id)
        guard !want.isEmpty else { return nil }
        var best: (String, ModelSpec)?
        for (have, input, output, context) in published where have.count >= 10 {
            guard want.hasPrefix(have) else { continue }
            if let current = best, current.0.count >= have.count { continue }
            best = (have, ModelSpec(
                context: context ?? 0,
                vision: false,
                input: input,
                output: output
            ))
        }
        return best?.1
    }

    /// The context window from a sibling route of the same model. `claude-fable-5` arrives once
    /// through the plan with no window and once through Bedrock with 200,000: same model, and
    /// the route that knows is the only source there is.
    static func publishedContext(for id: String) -> Int? {
        let want = canon(id)
        guard !want.isEmpty else { return nil }
        for (have, _, _, context) in published where have.count >= 10 {
            guard let context, context > 0 else { continue }
            if have == want || want.hasPrefix(have) { return context }
        }
        return nil
    }

    static func spec(for id: String) -> ModelSpec? {
        // Published rates answer first: a catalogue figure is measured, the table below is a
        // fallback written before the catalogue was wired in.
        if let borrowed = publishedSpec(for: id) { return borrowed }
        // The last path component, because a model reached through a custom endpoint arrives
        // prefixed: `aws-bedrock/claude-opus-4-5` and `openrouter/qwen3-coder` are the same
        // families as `claude-opus-4-5` and `qwen3-coder`, and matching the prefix of the
        // whole id found none of them, which is why custom connections showed no prices.
        let lowered = id.lowercased().split(separator: "/").last.map(String.init) ?? id.lowercased()
        // A first-match chain: these families are prefixes of each other, so an ordered list
        // reads better than a map and cannot have two answers for one id.
        func begins(_ prefix: String) -> Bool { lowered.hasPrefix(prefix) }
        if begins("claude-haiku") { return ModelSpec(context: 200_000, vision: true, input: 1, output: 5) }
        if begins("claude-opus") { return ModelSpec(context: 200_000, vision: true, input: 15, output: 75) }
        if begins("claude-sonnet") { return ModelSpec(context: 200_000, vision: true, input: 3, output: 15) }
        if begins("gpt-5-codex") { return ModelSpec(context: 400_000, vision: true, input: 1.25, output: 10) }
        if begins("gpt-6") || begins("gpt-5") { return ModelSpec(context: 400_000, vision: true, input: 1.25, output: 10) }
        if begins("o4") { return ModelSpec(context: 200_000, vision: true, input: 1.1, output: 4.4) }
        if begins("o3") { return ModelSpec(context: 200_000, vision: true, input: 2, output: 8) }
        if begins("deepseek") { return ModelSpec(context: 164_000, vision: false, input: 0.28, output: 0.42) }
        if begins("glm") { return ModelSpec(context: 200_000, vision: false, input: 0.6, output: 2.2) }
        if begins("kimi") { return ModelSpec(context: 256_000, vision: false, input: 0.6, output: 2.5) }
        if begins("minimax") { return ModelSpec(context: 204_000, vision: false, input: 0.3, output: 1.2) }
        if begins("qwen") { return ModelSpec(context: 262_000, vision: false, input: 0.3, output: 1.2) }
        if begins("gemini") { return ModelSpec(context: 1_000_000, vision: true, input: 1.25, output: 10) }
        if begins("grok") { return ModelSpec(context: 256_000, vision: true, input: 3, output: 15) }
        return nil
    }

    // MARK: Formatting

    /// A price per million tokens: `$15` round, `$1.25` and `$2.20` not. The trailing zero
    /// stays, because trimming it would put `$2.2` beside `$0.60` and read as a typo.
    static func perM(_ value: Double) -> String {
        value == value.rounded() ? "$\(Int(value))" : String(format: "$%.2f", value)
    }

    /// Tokens as a size: `200K`, `128K`, `1M`, never `1000K` or `200.0K`.
    ///
    /// A context window at a million tokens is the round figure vendors quote, and printing it
    /// as four digits and a K made a spec read as a price.
    static func kfmt(_ tokens: Int) -> String {
        guard tokens >= 1000 else { return String(tokens) }
        if tokens >= 1_000_000 {
            let millions = Double(tokens) / 1_000_000
            let trimmed = String(format: "%.1f", millions)
            return (trimmed.hasSuffix(".0") ? String(trimmed.dropLast(2)) : trimmed) + "M"
        }
        let thousands = Double(tokens) / 1000
        let trimmed = String(format: "%.1f", thousands)
        return (trimmed.hasSuffix(".0") ? String(trimmed.dropLast(2)) : trimmed) + "K"
    }

    // MARK: Seed

    /// The catalogue as the design draws it: fourteen models, sorted by name, each with the
    /// account behind it and the connection that serves it.
    ///
    /// This is the prototype's shape written out in Swift. When the page is wired to the
    /// gateway the rows come from `/v1/models` (ids and capabilities) plus the price table
    /// the proxy already holds, and this seed becomes the fallback for a fresh install — the
    /// case `docs/models.md` §7.2 describes, where a catalogue derived only from traffic is
    /// empty on the visit that decides whether the app looks like it knows anything.
    static let catalogue: [ModelRow] = [
        ModelRow(
            id: "claude-haiku-4.5", mark: "claude", providerLabel: "Claude",
            account: "Claude Max (you@example.com)",
            spec: ModelSpec(context: 200_000, vision: true, input: 1, output: 5)
        ),
        ModelRow(
            id: "claude-opus-4.1", mark: "claude", providerLabel: "Claude",
            account: "Claude Max (you@example.com)",
            spec: ModelSpec(context: 200_000, vision: true, input: 15, output: 75)
        ),
        ModelRow(
            id: "claude-sonnet-4.5", mark: "claude", providerLabel: "Claude",
            account: "Claude Max (you@example.com)",
            spec: ModelSpec(context: 200_000, vision: true, input: 3, output: 15)
        ),
        ModelRow(
            id: "cursor-fast", mark: "cursor", providerLabel: "Cursor",
            account: "Cursor",
            spec: ModelSpec(context: 128_000, vision: true, input: 1.25, output: 10)
        ),
        ModelRow(
            id: "cursor-slow", mark: "cursor", providerLabel: "Cursor",
            account: "Cursor",
            spec: ModelSpec(context: 128_000, vision: false, input: 2.5, output: 20)
        ),
        ModelRow(
            id: "deepseek-v3.2", mark: "commandcode", providerLabel: "Command Code",
            account: "Command Code Pro (you@example.com)",
            spec: ModelSpec(context: 164_000, vision: false, input: 0.28, output: 0.42)
        ),
        ModelRow(
            id: "glm-4.6", mark: "opencode", providerLabel: "OpenCode",
            account: "OpenCode",
            spec: ModelSpec(context: 200_000, vision: false, input: 0.6, output: 2.2)
        ),
        ModelRow(
            id: "gpt-5", mark: "openai", providerLabel: "OpenAI",
            account: "Codex Pro (you@example.com)",
            spec: ModelSpec(context: 400_000, vision: true, input: 1.25, output: 10)
        ),
        ModelRow(
            id: "gpt-5-codex", mark: "openai", providerLabel: "OpenAI",
            account: "Codex Pro (you@example.com)",
            spec: ModelSpec(context: 400_000, vision: true, input: 1.25, output: 10)
        ),
        ModelRow(
            id: "kimi-k2-thinking", mark: "commandcode", providerLabel: "Command Code",
            account: "Command Code Pro (you@example.com)",
            spec: ModelSpec(context: 256_000, vision: false, input: 0.6, output: 2.5)
        ),
        ModelRow(
            id: "minimax-m2", mark: "commandcode", providerLabel: "Command Code",
            account: "Command Code Pro (you@example.com)",
            spec: ModelSpec(context: 204_000, vision: false, input: 0.3, output: 1.2)
        ),
        ModelRow(
            id: "o4-mini", mark: "openai", providerLabel: "OpenAI",
            account: "Codex Pro (you@example.com)",
            spec: ModelSpec(context: 200_000, vision: true, input: 1.1, output: 4.4)
        ),
        ModelRow(
            id: "qwen3-coder", mark: "opencode", providerLabel: "OpenCode",
            account: "OpenCode",
            spec: ModelSpec(context: 256_000, vision: false, input: 0.3, output: 1.2)
        ),
        ModelRow(
            id: "qwen3-max", mark: "commandcode", providerLabel: "Command Code",
            account: "Command Code Pro (you@example.com)",
            spec: ModelSpec(context: 256_000, vision: false, input: 1.2, output: 6)
        ),
    ]
}
