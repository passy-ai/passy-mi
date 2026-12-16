import AppKit
import SwiftUI

/// The Cards page, ported from the web prototype (`components/CardsScreen.tsx`).
///
/// A card is a virtual key **and** a routing table: the string an agent authenticates
/// with, plus the providers it may spend and the trace endpoints its spans go to. So the
/// page is one list of cards that open in place — a disclosure, not a navigation — and
/// every control on a card is about that one key.
///
/// The measurements and tokens here are the prototype's, not this app's older ones: the
/// page is being built to a design that exists, and a near-match in the app's own palette
/// would look like a different page that happens to be about cards. `PageStyle` is the web
/// `globals.css` block, written out.
struct CardsScreen: View {
    @Environment(\.passyTheme) private var theme

    /// Owned by the shell. The flow's second page adds cards to this same store, so a card
    /// created there is on this page the moment the flow closes.
    var model: CardsModel


    @State private var shelf: Shelf
    @State private var query: String
    /// Writes a card to the gateway before it is drawn. A card that lives only in this
    /// window has a token the gateway has never seen, and the first request under it comes
    /// back 401 "API key is invalid" — which is exactly what it did.
    var onCreate: ((CardRecord) async -> CardRecord)? = nil
    /// Mints a new key for a card and writes it to the gateway, returning the record the page
    /// should draw. A rotation that only changed the panel's copy would leave an agent holding
    /// a key the panel no longer shows and the gateway no longer accepts.
    var onRotateCard: ((CardRecord) async -> CardRecord)? = nil

    /// Whether there is anything to put on a card. A key with no provider behind it routes
    /// nothing, so an empty page with no providers is two problems, and the sentence names
    /// the one that has to be fixed first.
    var hasProviders = true
    /// The way to the page that fixes it.
    var onOpenConnections: () -> Void = {}
    /// The way to the span page, which is the Connections tab's Traces shelf. A card's other
    /// empty list needs its own door: both hints said "add one under ..." and only one of the
    /// two destinations was reachable from here.
    var onOpenTraces: () -> Void = {}

    @State private var openID: String?
    /// The `--card` argument, held until the cards it names exist.
    @State private var pendingOpen: String?
    /// The card being written: an empty block at the top of the list, opened, using the same
    /// component as an existing card's editor. It is not in the model until Save, so pressing
    /// `+` and then walking away leaves no half-made card behind.
    @State private var draft: CardRecord?

    /// A capture cannot click, so the states that matter are settable from the command
    /// line: `--tab cards [--card <id|name>] [--shelf archived] [--search <text>]`.
    /// Read here rather than in `.task`, which runs after the first frame has already been
    /// photographed.
    init(
        model: CardsModel? = nil,
        hasProviders: Bool = true,
        onCreate: ((CardRecord) async -> CardRecord)? = nil,
        onRotateCard: ((CardRecord) async -> CardRecord)? = nil,
        onOpenConnections: @escaping () -> Void = {},
        onOpenTraces: @escaping () -> Void = {}
    ) {
        let args = ProcessInfo.processInfo.arguments
        func value(_ flag: String) -> String? {
            guard let i = args.firstIndex(of: flag), i + 1 < args.count else { return nil }
            return args[i + 1]
        }
        let seeded = model ?? CardsModel.seeded()
        // `--archive <name>` retires a seeded card, so the read-only shelf and its own
        // footer are photographable at all.
        if let name = value("--archive"),
           let card = seeded.cards.first(where: { $0.name == name || $0.id == name }) {
            seeded.archive(card.id)
        }
        let shelf = value("--shelf").flatMap { Shelf(rawValue: $0.capitalized) } ?? .active
        // Resolved against the model it was handed, which for a capture of a real install is
        // empty: cards arrive from the gateway's document in `.task`, after this runs. The
        // name is kept and matched when they land, so `--card Default` photographs an open
        // card on a live install rather than nothing.
        _openID = State(initialValue: value("--card").flatMap { wanted in
            seeded.all.first { $0.id == wanted || $0.name == wanted }?.id
        })
        _pendingOpen = State(initialValue: value("--card"))
        self.model = seeded
        self.hasProviders = hasProviders
        self.onCreate = onCreate
        self.onRotateCard = onRotateCard
        self.onOpenConnections = onOpenConnections
        self.onOpenTraces = onOpenTraces
        _shelf = State(initialValue: shelf)
        _query = State(initialValue: value("--search") ?? "")
    }

    enum Shelf: String, CaseIterable {
        case active = "Active"
        case archived = "Archived"
    }

    private var trimmedQuery: String { query.trimmingCharacters(in: .whitespaces).lowercased() }

    private var list: [CardRecord] {
        shelf == .archived ? model.archived : model.cards
    }

    /// A card is searched by the name you gave it and by the key it issues: the two facts
    /// a row prints, so nothing on screen is unsearchable.
    private var shown: [CardRecord] {
        guard !trimmedQuery.isEmpty else { return list }
        return list.filter { "\($0.name) \($0.key)".lowercased().contains(trimmedQuery) }
    }

    /// One saved card, as the list draws it.
    ///
    /// Broken out of `body` rather than inlined: the block gained the two "add one under ..."
    /// links, and the resulting expression was more than the type checker would solve in one
    /// piece. A named builder also gives the scroll rule somewhere to live.
    private func row(_ card: CardRecord) -> some View {
        CardBlock(
            card: card,
            archived: shelf == .archived,
            choices: model.providerChoices,
            open: openID == card.id,
            onToggle: {
                openID = openID == card.id ? nil : card.id
            },
            onSave: { saved in
                model.update(saved)
                openID = nil
                // The form edited a record; the document is what the next load reads. Until
                // this call the Save changed nothing on disk, which is why a provider could be
                // switched on and disappear again on the next reload.
                Task { await GatewayController.shared?.saveCard(saved) }
            },
            onArchive: {
                model.archive(card.id)
                openID = nil
                Task { await GatewayController.shared?.setCardArchived(card.id, archived: true) }
            },
            // The shelf follows the card back: restoring is the act of putting it to work
            // again, so leaving the reader on an emptier archive would answer the click
            // with nothing.
            onRestore: {
                model.restore(card.id)
                shelf = .active
                openID = nil
                Task { await GatewayController.shared?.setCardArchived(card.id, archived: false) }
            },
            onDelete: { model.delete(card.id) },
            onRotate: {
                openID = card.id
                if let onRotateCard {
                    Task {
                        let rotated = await onRotateCard(card)
                        model.replace(card.id, with: rotated)
                        openID = rotated.id
                    }
                } else {
                    var rotated = card
                    rotated.key = CardsModel.newKey()
                    model.update(rotated)
                }
            },
            onOpenConnections: onOpenConnections,
            onOpenTraces: onOpenTraces
        )
        // An open card is taller than a shut one, and its fields appear below the title:
        // opening it brings its top to the top of the viewport so the fields are on screen
        // rather than half off it.
        .background {
            if openID == card.id || model.revealID == card.id {
                ScrollsIntoView(margin: 8)
            }
        }
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header

            VStack(spacing: 12) {
                if let draft, shelf == .active, trimmedQuery.isEmpty {
                    CardBlock(
                        choices: model.providerChoices,
                        open: true,
                        onSave: { saved in
                            // The gateway is the one that decides a card exists. Written in a
                            // task so the field closes at once; the record it returns carries
                            // the token the gateway will honour.
                            self.draft = nil
                            model.add(saved)
                            openID = saved.id
                            if let onCreate {
                                Task {
                                    let persisted = await onCreate(saved)
                                    // The record the gateway minted replaces the draft this
                                    // page drew under a placeholder id and a key the gateway
                                    // never saw. Looking it up by the new id found nothing,
                                    // so the draft stayed on screen with a dead key until a
                                    // reload happened to replace the whole list.
                                    model.replace(saved.id, with: persisted)
                                    model.update(persisted)
                                    if openID == saved.id { openID = persisted.id }
                                }
                            }
                        },
                        onDelete: {
                            // Delete on a card that does not exist yet cancels it: the trash
                            // is where a draft goes, and the list returns to what it was.
                            self.draft = nil
                        },
                        onOpenConnections: onOpenConnections,
                        onOpenTraces: onOpenTraces
                    )
                    .background {
                        ScrollsIntoView(margin: 8)
                    }
                }

                ForEach(shown) { card in
                    row(card)
                }

                // The archived shelf is empty often enough that a sentence about it would be
                // read on every visit; the chip already says what it holds.
                if shown.isEmpty, draft == nil, !trimmedQuery.isEmpty || shelf == .active {
                    if trimmedQuery.isEmpty, shelf == .active {
                        // The same sentence Models uses: what there is not, then the one thing
                        // that makes it. A page that only says "none" leaves the reader to find
                        // the verb on their own.
                        emptyCards
                    } else {
                        Text("No cards match this search.")
                            .font(.system(size: 11))
                            .foregroundStyle(PageStyle.muted(theme))
                            .frame(maxWidth: .infinity)
                            .padding(.vertical, 20)
                    }
                }

            }
            .padding(.top, 4)
            .padding(.bottom, 4)
            .id(PageScrollAnchor.content(for: .cards))
        }
        .scrollTargetLayout()
        // The reveal is one visit's: the probe has fired by the time this runs, and a card
        // added now must not pull the list the next time the page is opened.
        .task {
            guard model.revealID != nil else { return }
            try? await Task.sleep(for: .milliseconds(600))
            model.revealID = nil
        }
        // A capture's `--card` arrives before the gateway's cards do, so it is matched again
        // once they are on the page. Resolved once and then dropped, so opening a card by hand
        // afterwards is not undone.
        .onChange(of: model.all.count) { _, _ in resolvePendingOpen() }
        .task { resolvePendingOpen() }
    }

    /// Matches `--card` against the cards that are on the page now, then forgets it.
    private func resolvePendingOpen() {
        guard let wanted = pendingOpen, openID == nil else { return }
        guard let card = model.all.first(where: { $0.id == wanted || $0.name == wanted }) else { return }
        openID = card.id
        pendingOpen = nil
    }

    /// "No cards yet" and the link that fixes it, in the Models page's shape: the sentence,
    /// then the one control that changes it.
    private var emptyCards: some View {
        HStack(spacing: 4) {
            Text("No cards yet.")
            if hasProviders {
                link("Create your first card") { openDraft() }
            } else {
                Text("Add a provider on")
                link("Connections") { onOpenConnections() }
            }
        }
        .font(.system(size: 11))
        .foregroundStyle(PageStyle.muted(theme))
        .frame(maxWidth: .infinity)
        .padding(.vertical, 24)
    }

    /// A link in the Models page's own recipe, so the two empty pages do not wear two
    /// different kinds of link.
    private func link(_ title: String, _ action: @escaping () -> Void) -> some View {
        Button(title, action: action)
            .buttonStyle(.plain)
            .foregroundStyle(PageStyle.ink(theme).opacity(0.85))
            .underline()
    }

    /// `+` opens an empty card at the top of the list. One verb, one shape: the card you are
    /// making looks like the card you will edit later, because it is the same component.
    private func openDraft() {
        openID = nil
        draft = CardRecord(
            id: "draft",
            name: "",
            key: CardsModel.newKey(),
            providers: [],
            traces: []
        )
    }

    /// One row, as on Providers: the search, then the one chip that switches shelves. The
    /// `+` sits at the end because adding a card is the page's one verb, and it does not
    /// change what you are looking at, so it does not get a row of its own.
    private var header: some View {
        HStack(spacing: 6) {
            PageSearchField(text: $query, placeholder: "Search cards", width: PageSearchField.listWidth)

            PageModeChip(
                title: shelf.rawValue,
                counts: [
                    Shelf.active.rawValue: model.cards.count,
                    Shelf.archived.rawValue: model.archived.count,
                ],
                options: Shelf.allCases.map(\.rawValue)
            ) { next in
                guard let picked = Shelf(rawValue: next) else { return }
                shelf = picked
                openID = nil
                query = ""
            }

            Spacer(minLength: 0)

            if shelf == .active {
                Button {
                    openDraft()
                } label: {
                    PageGlyph(symbol: "plus", size: 16, weight: .regular)
                        .frame(width: 30, height: 30)
                        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
                        .foregroundStyle(PageStyle.ink(theme))
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Add new card")
            }
        }
        .padding(.bottom, 10)
        // The shelf chip's menu is drawn inside this row, so the row has to own the space the
        // menu measures itself in.
        .liftsOpenChipMenu()
    }
}

// MARK: - A card

/// One card, closed or open, new or archived.
///
/// Its fields live in the card, not in a sheet: opening pushes nothing, moves nothing, and
/// the same shape is used to create one.
/// The card, opened or shut. Not private: the flow's last page shows a card, and it shows
/// this one rather than a second drawing of it.
struct CardBlock: View {
    @Environment(\.passyTheme) private var theme

    var card: CardRecord?
    var open = false
    var archived = false
    /// The providers this card can be scoped to, from the gateway. Passed in rather than
    /// read from the page's model because this block is drawn by the flow too, where there
    /// is no cards model at all.
    /// Empty by default: a card's marks come from the connections it actually has, and a
    /// reference set here drew six glyphs for a card made of three.
    var choices: [ProviderChoice] = []

    var onToggle: (() -> Void)?
    var onSave: (CardRecord) -> Void
    var onArchive: (() -> Void)?
    var onRestore: (() -> Void)?
    var onDelete: (() -> Void)?
    var onRotate: (() -> Void)?
    /// Where "add one under ..." sends you. Nil in a capture and in the flow, which have no
    /// tab bar to switch.
    var onOpenConnections: (() -> Void)?
    /// The traces page lives behind the Connections tab's third shelf, so one press has to
    /// open the tab *and* the shelf; a bare tab switch landed on Subscriptions.
    var onOpenTraces: (() -> Void)?

    @State private var name: String
    @State private var providers: [String]
    @State private var traceIDs: [String]
    @State private var revealed = false
    @State private var copied = false
    @State private var confirming: Confirmation?
    @State private var hoveringTitle = false
    @FocusState private var nameFocused: Bool

    private enum Confirmation { case archive, delete, rotate }

    init(
        card: CardRecord? = nil,
        archived: Bool = false,
        choices: [ProviderChoice] = [],
        open: Bool = false,
        onToggle: (() -> Void)? = nil,
        onSave: @escaping (CardRecord) -> Void,
        onArchive: (() -> Void)? = nil,
        onRestore: (() -> Void)? = nil,
        onDelete: (() -> Void)? = nil,
        onRotate: (() -> Void)? = nil,
        onOpenConnections: (() -> Void)? = nil,
        onOpenTraces: (() -> Void)? = nil
    ) {
        self.card = card
        self.open = open
        self.archived = archived
        self.choices = choices
        self.onToggle = onToggle
        self.onSave = onSave
        self.onArchive = onArchive
        self.onRestore = onRestore
        self.onDelete = onDelete
        self.onRotate = onRotate
        self.onOpenConnections = onOpenConnections
        self.onOpenTraces = onOpenTraces
        _name = State(initialValue: card?.name ?? "")
        _providers = State(initialValue: card?.providers ?? [])
        _traceIDs = State(initialValue: card?.traces ?? [])
        // A capture cannot press the eye, and the full key is the one line whose length and
        // spacing are worth a still frame.
        _revealed = State(
            initialValue: ProcessInfo.processInfo.arguments.contains("--reveal-key")
        )
    }

    private var expanded: Bool { open }

    /// A card carries no money: caps belong to the providers, where the invoices are.
    /// Comparing name, providers and traces is the whole of "has this card changed", and
    /// the two lists compare as sets, so reordering is not a change.
    private var dirty: Bool {
        // A card that does not exist yet has nothing to differ from: its Save is enabled the
        // moment the form is valid.
        guard let card else { return true }
        return name != card.name
            || providers.sorted() != card.providers.sorted()
            || traceIDs.sorted() != card.traces.sorted()
    }

    private var canSave: Bool {
        !name.trimmingCharacters(in: .whitespaces).isEmpty && !providers.isEmpty
    }

    private var enabled: Bool { canSave && dirty }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            titleRow

            if card != nil {
                keyLine
            }

            if !expanded, !providers.isEmpty || !traceIDs.isEmpty {
                marksRow.padding(.top, 5)
            }

            if expanded {
                fields
            }
        }
        .padding(.top, 8)
        .padding(.bottom, 10)
        .padding(.leading, 10)
        .padding(.trailing, 14)
        .background(PageStyle.card(theme), in: RoundedRectangle(cornerRadius: 14, style: .continuous))
        .animation(.easeOut(duration: 0.14), value: expanded)
    }

    // MARK: Title

    /// The title is the summary while the card is shut, the tap target that opens it, and
    /// the name field once it is open — one name, edited where it is read, rather than a
    /// duplicate "Card name" label further down.
    private var titleRow: some View {
        HStack(spacing: 7) {
            if expanded, !archived {
                // The prompt carries its own colour: an unbranded placeholder inherits the
                // field's ink and, while the field is focused, prints in white on a white
                // card — the one label this page cannot afford to lose.
                TextField(
                    "",
                    text: $name,
                    prompt: Text("e.g. Production")
                        .foregroundStyle(PageStyle.muted(theme))
                )
                    .textFieldStyle(.plain)
                    .font(.system(size: 13.5))
                    .foregroundStyle(PageStyle.ink(theme))
                    .focused($nameFocused)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    // The field sits where the shut title sat. The title is a Button whose
                    // label carries 2pt of horizontal padding for its hover highlight, and
                    // the field had none, so opening a card shifted the name 2pt left. Two
                    // frames of the same row that disagree about where the text starts read
                    // as the card moving rather than as the card opening.
                    .padding(.horizontal, 2)
            } else {
                Button {
                    onToggle?()
                } label: {
                    Text(displayName)
                        .font(.system(size: 13.5))
                        .foregroundStyle(PageStyle.ink(theme))
                        .lineLimit(1)
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .padding(.horizontal, 2)
                        .background(
                            hoveringTitle ? PageStyle.fill(theme) : .clear,
                            in: RoundedRectangle(cornerRadius: 6, style: .continuous)
                        )
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .onHover { hoveringTitle = $0 }
            }

            // The eye and the copy act on the key but belong on the name's line, where they
            // are found without reading down to the string.
            if card != nil {
                PageIconButton(
                    symbol: revealed ? "eye.slash" : "eye",
                    help: revealed ? "Hide key" : "Show key",
                    size: 13,
                    side: 18
                ) {
                    revealed.toggle()
                }

                PageIconButton(
                    symbol: copied ? "checkmark" : "doc.on.doc",
                    help: copied ? "Copied" : "Copy key",
                    tint: copied ? PageStyle.green(theme) : nil,
                    size: 13,
                    weight: copied ? .bold : .regular,
                    side: 18
                ) {
                    copyKey()
                }
            }

            PageIconButton(
                symbol: "chevron.down",
                help: expanded ? "Collapse" : "Expand",
                tint: PageStyle.ink(theme).opacity(0.25),
                size: 15,
                rotation: expanded ? .degrees(180) : .zero,
                side: 18
            ) {
                onToggle?()
            }
        }
        .padding(.horizontal, 6)
        .padding(.vertical, 2)
        // The bleed: the highlight grows 6pt past the card's padding without moving a word.
        .padding(.horizontal, -6)
    }

    private var displayName: String {
        let trimmed = name.trimmingCharacters(in: .whitespaces)
        return trimmed.isEmpty ? "New card" : trimmed
    }

    // MARK: Key

    private var keyLine: some View {
        // 3pt, not 6: the rotate button belongs to the key it replaces, and a gap the width
        // of the glyph read as a separate control at the end of the row.
        HStack(spacing: 3) {
            if let card {
                if revealed {
                    Text(card.key)
                        .font(.system(size: 10.5))
                        .foregroundStyle(PageStyle.muted(theme))
                        .lineLimit(1)
                        .truncationMode(.middle)
                        .textSelection(.enabled)
                } else {
                    // The dots are drawn a size up: `•` at 11 reads as dust.
                    HStack(spacing: 0) {
                        Text("••••")
                            .font(.system(size: 13))
                        Text(String(card.key.suffix(4)))
                            .font(.system(size: 10.5))
                    }
                    .foregroundStyle(PageStyle.muted(theme))
                    .lineLimit(1)
                }

                if expanded, !archived {
                    Button {
                        confirming = .rotate
                    } label: {
                        // Centred by the row rather than nudged down: the old 1.5pt offset
                        // made up for the glyph's own bearing and left it half a point low
                        // beside a 10.5pt suffix.
                        PageGlyph(symbol: "arrow.clockwise", size: 10, weight: .medium)
                            .frame(width: 14, height: 14)
                            .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .foregroundStyle(PageStyle.muted(theme))
                    .help("Rotate key")
                }
            }
        }
    }

    private func copyKey() {
        guard let card else { return }
        let pasteboard = NSPasteboard.general
        pasteboard.clearContents()
        pasteboard.setString(card.key, forType: .string)
        copied = true
        Task {
            try? await Task.sleep(nanoseconds: 1_400_000_000)
            copied = false
        }
    }

    // MARK: Marks

    /// The vendor slug behind a connection id, for the mark. A card stores provider ids, so
    /// without this every mark would be looked up by an id and fall back to the generic one.
    private func mark(for provider: String) -> String {
        choices.first { $0.id == provider }?.mark ?? provider
    }

    /// What the key reaches, drawn as the providers' own clean marks: the icons say which
    /// accounts, and the card stays three short lines.
    private var marksRow: some View {
        HStack(spacing: 6) {
            // Only marks this card can actually turn off. An id the provider list no longer
            // knows drew a mark with no row behind it, which read as a connection somebody
            // had added and could not remove.
            ForEach(providers.filter { id in choices.contains { $0.id == id } }, id: \.self) { provider in
                PageProviderMark(provider: mark(for: provider), size: 14)
            }

            ForEach(traceIDs, id: \.self) { id in
                if let endpoint = CardsModel.endpoints.first(where: { $0.id == id }) {
                    TraceMarkView(id: traceMarkID(endpoint.name), theme: theme)
                }
            }
        }
    }

    // MARK: Open fields

    private var fields: some View {
        VStack(alignment: .leading, spacing: 0) {
            section("Providers") {
                ForEach(choices) { choice in
                    let isFirst = choice.id == choices.first?.id
                    let on = providers.contains(choice.id)
                    rowDivider(!isFirst)

                    HStack(alignment: .top, spacing: 8) {
                        VStack(alignment: .leading, spacing: 2) {
                            HStack(spacing: 6) {
                                PageProviderMark(provider: choice.mark, size: 15)
                                Text(choice.label)
                                    .font(.system(size: 12))
                                    .foregroundStyle(on ? PageStyle.ink(theme) : PageStyle.ink(theme).opacity(0.6))
                                    .lineLimit(1)
                            }
                            Text(choice.detail)
                                .font(.system(size: 10))
                                .foregroundStyle(PageStyle.muted(theme))
                                .lineLimit(1)
                        }

                        Spacer(minLength: 0)

                        if archived {
                            // Read-only, drawn as the state rather than as a control: a
                            // switch that looks live and does nothing is a lie.
                            ReadonlySwitch(on: on)
                        } else {
                            PageSwitch(on: on) { next in
                                if next {
                                    providers.append(choice.id)
                                } else {
                                    providers.removeAll { $0 == choice.id }
                                }
                            }
                            .help("Accept \(choice.label) on this card")
                        }
                    }
                    .padding(.top, isFirst ? 2 : 6)
                    .padding(.bottom, 6)
                }
            }

            section("Traces") {
                ForEach(CardsModel.endpoints) { endpoint in
                    let on = traceIDs.contains(endpoint.id)
                    if endpoint.id != CardsModel.endpoints.first?.id {
                        rowDivider(true)
                    }

                    HStack(alignment: .top, spacing: 8) {
                        TraceMarkView(id: traceMarkID(endpoint.name), theme: theme)
                            .padding(.top, 1)

                        VStack(alignment: .leading, spacing: 2) {
                            Text(endpoint.name)
                                .font(.system(size: 12))
                                .foregroundStyle(on ? PageStyle.ink(theme) : PageStyle.ink(theme).opacity(0.6))
                                .lineLimit(1)
                            Text(endpoint.displayURL)
                                .font(.system(size: 10))
                                .foregroundStyle(PageStyle.muted(theme))
                                .lineLimit(1)
                        }

                        Spacer(minLength: 0)

                        if archived {
                            ReadonlySwitch(on: on)
                        } else {
                            PageSwitch(on: on) { next in
                                if next {
                                    traceIDs.append(endpoint.id)
                                } else {
                                    traceIDs.removeAll { $0 == endpoint.id }
                                }
                            }
                            .help("Send traces to \(endpoint.name) from this card")
                        }
                    }
                    .padding(.top, 6)
                    .padding(.bottom, 6)
                }

                if choices.isEmpty {
                    // The sentence used to name a page and leave you to find it. Both hints
                    // are now the link they describe: the card is the page you came from,
                    // and "under Traces" was an address with no door.
                    hint("No providers yet. Add one under") {
                        Text("Connections.")
                    } action: { onOpenConnections?() }
                }

                if CardsModel.endpoints.isEmpty {
                    hint("No endpoints yet. Add one under") {
                        Text("Traces.")
                    } action: { onOpenTraces?() }
                }
            }

            if let confirming {
                confirmBox(confirming)
            } else {
                footer
            }
        }
        .padding(.top, 2)
    }

    /// A hint whose destination is a link, in the page's own recipe.
    ///
    /// The sentence is split so the link is the page's name and nothing else: "Add one under
    /// Connections." reads as one line, and the underlined word is exactly the place the
    /// press goes. When there is nowhere to go the text still shows -- unlinked -- because a
    /// capture has no tab bar and a hint with a door and no handle is better than no hint.
    private func hint(
        _ sentence: String,
        @ViewBuilder destination: () -> Text,
        action: @escaping () -> Void
    ) -> some View {
        HStack(spacing: 4) {
            Text(sentence)
            if onOpenConnections != nil || onOpenTraces != nil {
                Button(action: action) {
                    destination()
                        .underline()
                        .foregroundStyle(PageStyle.ink(theme).opacity(0.85))
                }
                .buttonStyle(.plain)
            } else {
                destination()
            }
        }
        .font(.system(size: 10))
        .foregroundStyle(PageStyle.muted(theme))
        .padding(.vertical, 4)
    }

    private func section<Content: View>(
        _ title: String, @ViewBuilder content: () -> Content
    ) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title)
                .font(.system(size: 10))
                .tracking(0.3)
                .foregroundStyle(PageStyle.muted(theme))
                .padding(.bottom, 2)
            content()
        }
        .padding(.top, 6)
        .padding(.bottom, 4)
    }

    private func rowDivider(_ shown: Bool) -> some View {
        Rectangle()
            .fill(PageStyle.rule(theme).opacity(0.7))
            .frame(height: 1)
            .opacity(shown ? 1 : 0)
    }

    // MARK: Confirmation

    /// Any destructive act stops and asks, and the question is drawn in the card where the
    /// answer applies. Only the permanent delete is red, and only while asking.
    private func confirmBox(_ kind: Confirmation) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(question(kind))
                .font(.system(size: 10.5))
                .lineSpacing(2)
                .foregroundStyle(PageStyle.ink(theme))
                .fixedSize(horizontal: false, vertical: true)

            HStack(spacing: 6) {
                Button("Cancel") { confirming = nil }
                    .buttonStyle(.plain)
                    .font(.system(size: 11))
                    .foregroundStyle(PageStyle.muted(theme))
                    .frame(height: 26)
                    .padding(.horizontal, 8)
                    .background(Color.clear, in: RoundedRectangle(cornerRadius: 6))
                    .contentShape(Rectangle())

                Spacer(minLength: 0)

                Button {
                    switch kind {
                    case .archive:
                        onArchive?()
                    case .delete:
                        onDelete?()
                    case .rotate:
                        onRotate?()
                        // A new key is only useful if you can read it.
                        revealed = true
                        confirming = nil
                    }
                } label: {
                    Text(kind == .archive ? "Archive" : kind == .delete ? "Delete" : "Rotate")
                        .font(.system(size: 11, weight: .semibold))
                        // White only on the red: the neutral confirm sits on an ink plate,
                        // which is white in light mode and near-black in dark.
                        .foregroundStyle(kind == .delete ? Color.white : PageStyle.onInk(theme))
                        .frame(height: 26)
                        .padding(.horizontal, 10)
                        .background(
                            kind == .delete ? Color(hex: 0xDC2626) : PageStyle.ink(theme),
                            in: RoundedRectangle(cornerRadius: 6)
                        )
                }
                .buttonStyle(.plain)
            }
            .padding(.top, 8)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 10, style: .continuous))
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 1)
        )
        .padding(.top, 4)
    }

    private func question(_ kind: Confirmation) -> String {
        let what = name.trimmingCharacters(in: .whitespaces).isEmpty ? "this card" : displayName
        switch kind {
        case .archive:
            return "Archive \(what)? It stops routing, and its key and history are kept."
        case .delete:
            return "Delete \(what) permanently? Its key stops working and its history is lost. This cannot be undone."
        case .rotate:
            return "Rotate this key? The current one stops working immediately."
        }
    }

    // MARK: Footer

    private var footer: some View {
        HStack(spacing: 8) {
            if archived {
                Button { onRestore?() } label: {
                    HStack(spacing: 4) {
                        PageGlyph(symbol: "arrow.uturn.backward", size: 13, weight: .medium)
                        Text("Restore").font(.system(size: 11.5, weight: .medium))
                    }
                    .foregroundStyle(PageStyle.muted(theme))
                    .frame(height: 30)
                    .padding(.horizontal, 8)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Restore card")

                Button { confirming = .delete } label: {
                    PageGlyph(symbol: "trash", size: 14, weight: .medium)
                        .foregroundStyle(PageStyle.muted(theme))
                        .frame(width: 30, height: 30)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Delete permanently")
            } else {
                Button { confirming = .archive } label: {
                    PageGlyph(symbol: "archivebox", size: 14, weight: .medium)
                        .foregroundStyle(PageStyle.muted(theme))
                        .frame(width: 30, height: 30)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help("Archive card")
            }

            Spacer(minLength: 0)

            if !archived {
                Button { commit() } label: {
                    Text("Save")
                        .font(.system(size: 11.5, weight: .semibold))
                    .foregroundStyle(enabled ? PageStyle.onInk(theme) : PageStyle.disabledInk(theme))
                    .frame(height: 30)
                    .padding(.horizontal, 12)
                    // Dim the fill, not the whole button: opacity on the label as well left
                    // "Save" as white on a nearly-white plate, which is not a disabled
                    // control, it is a missing one.
                    .background(
                        PageStyle.ink(theme).opacity(enabled ? 1 : 0.3),
                        in: RoundedRectangle(cornerRadius: 7)
                    )
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                // Not `.disabled`: SwiftUI dims a disabled button on its own, which stacked
                // a second 30% on top of the fill and left "Save" as white on white. The
                // dimming is ours, so the control is only made unclickable.
                .allowsHitTesting(enabled)
            }
        }
        .padding(.top, 2)
    }

    private func commit() {
        guard enabled else { return }
        onSave(CardRecord(
            id: card?.id ?? "c\(Int(Date().timeIntervalSince1970 * 1000))",
            name: name.trimmingCharacters(in: .whitespaces),
            key: card?.key ?? CardsModel.newKey(),
            // Only ids this panel can see. A card that arrived with a provider the document
            // no longer has would otherwise be written back with that id for ever, and the
            // row for it has no switch, so it survived every save and every reload.
            providers: providers.filter { id in choices.contains { $0.id == id } },
            traces: traceIDs
        ))
    }
}

// MARK: - Controls


// MARK: - Trace marks

/// The mark a trace endpoint wears, in the same 16pt slot the provider rows use.
///
/// Every one of them is ink or nothing — never a brand colour: a trace list is read down a
/// column of names, and two marks with strong colours of their own pull the eye off the
/// names they belong to.
private struct TraceMarkView: View {
    var id: String
    var theme: Passy.Theme?

    /// A bitmap mark, from `Resources/Logos`, for the one service whose own shape is a PNG.
    static func png(_ stem: String) -> NSImage? {
        guard let url = Bundle.main.url(forResource: stem, withExtension: "png", subdirectory: "Logos"),
              let image = NSImage(contentsOf: url) else { return nil }
        return image
    }

    var body: some View {
        switch id {
        case "laminar":
            LaminarMark()
                .fill(PageStyle.ink(theme), style: FillStyle(eoFill: true))
                .frame(width: 16, height: 16)
        case "langsmith":
            // LangSmith's four leaves, from the site's own favicon.
            LangSmithMark()
                .fill(PageStyle.ink(theme))
                .frame(width: 16, height: 16)
        case "langfuse":
            // The braid is a bitmap: its alpha channel becomes the shape and the ink behind
            // it is the colour, which is how a PNG takes the theme.
            Rectangle()
                .fill(PageStyle.ink(theme))
                .frame(width: 16, height: 16)
                .mask {
                    if let image = TraceMarkView.png("langfuse") {
                        Image(nsImage: image)
                            .resizable()
                            .scaledToFit()
                            .frame(width: 16, height: 16)
                    }
                }
        case "local":
            PageGlyph(symbol: "terminal", size: 10, weight: .medium)
                .foregroundStyle(PageStyle.ink(theme))
                .frame(width: 16, height: 16)
                .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 5, style: .continuous))
        default:
            // A custom endpoint wears the app's own mark, because there is no third party
            // to credit.
            PassyMarkView(size: 16)
        }
    }
}

/// LangSmith's four leaves, from the site's own favicon, at the same 24pt canvas.
private struct LangSmithMark: Shape {
    func path(in rect: CGRect) -> Path {
        var path = Path()
        path.move(to: CGPoint(x: 8.5, y: 15.1))
        path.addCurve(to: CGPoint(x: 8.5, y: 6.0),
                      control1: CGPoint(x: 9.7, y: 14.0), control2: CGPoint(x: 10.5, y: 7.2))
        path.addLine(to: CGPoint(x: 4.0, y: 1.3))
        path.addCurve(to: CGPoint(x: 4.0, y: 10.6),
                      control1: CGPoint(x: 2.8, y: 2.6), control2: CGPoint(x: 2.8, y: 9.4))
        path.closeSubpath()

        path.move(to: CGPoint(x: 18.3, y: 15.6))
        path.addCurve(to: CGPoint(x: 9.0, y: 15.6),
                      control1: CGPoint(x: 17.0, y: 14.3), control2: CGPoint(x: 10.2, y: 14.3))
        path.addLine(to: CGPoint(x: 13.6, y: 20.2))
        path.addCurve(to: CGPoint(x: 22.9, y: 20.2),
                      control1: CGPoint(x: 14.9, y: 21.5), control2: CGPoint(x: 21.7, y: 21.5))
        path.closeSubpath()

        path.move(to: CGPoint(x: 4.0, y: 20.2))
        path.addCurve(to: CGPoint(x: 8.5, y: 22.1),
                      control1: CGPoint(x: 5.2, y: 21.5), control2: CGPoint(x: 6.8, y: 22.1))
        path.addLine(to: CGPoint(x: 8.5, y: 15.6))
        path.addLine(to: CGPoint(x: 2.0, y: 15.6))
        path.addCurve(to: CGPoint(x: 4.0, y: 20.2),
                      control1: CGPoint(x: 2.0, y: 17.3), control2: CGPoint(x: 2.8, y: 19.0))
        path.closeSubpath()

        path.move(to: CGPoint(x: 20.0, y: 8.8))
        path.addCurve(to: CGPoint(x: 10.8, y: 8.8),
                      control1: CGPoint(x: 18.9, y: 7.5), control2: CGPoint(x: 12.1, y: 7.5))
        path.addLine(to: CGPoint(x: 15.5, y: 13.4))
        path.closeSubpath()

        let scale = min(rect.width, rect.height) / 24
        return path.applying(CGAffineTransform(scaleX: scale, y: scale))
    }
}

/// Laminar's own mark: the disc from their favicon, with the D cut out of it.
///
/// Drawn as two subpaths filled even-odd, which is what "cut out" means here: the D is not
/// painted in the background colour, it is a hole, so the mark sits on any surface.
private struct LaminarMark: Shape {
    func path(in rect: CGRect) -> Path {
        let scale = min(rect.width, rect.height) / 24
        var path = Path()
        path.addEllipse(in: CGRect(x: 0, y: 0, width: 24, height: 24))

        // The D: a straight left edge and a half-round right one, from the source path.
        let top: CGFloat = 5.92, bottom: CGFloat = 18.08
        let left: CGFloat = 6.05, right: CGFloat = 17.94
        let radius = (bottom - top) / 2
        let mid = (top + bottom) / 2
        var d = Path()
        d.move(to: CGPoint(x: left, y: top))
        d.addLine(to: CGPoint(x: right - radius, y: top))
        d.addArc(
            center: CGPoint(x: right - radius, y: mid),
            radius: radius,
            startAngle: .degrees(-90),
            endAngle: .degrees(90),
            clockwise: false
        )
        d.addLine(to: CGPoint(x: left, y: bottom))
        d.closeSubpath()
        path.addPath(d)

        return path.applying(CGAffineTransform(scaleX: scale, y: scale))
    }
}

/// Which mark a saved endpoint wears, from the name it was stored under.
private func traceMarkID(_ name: String) -> String {
    let n = name.trimmingCharacters(in: .whitespaces).lowercased()
    if n == "laminar" { return "laminar" }
    if n == "langfuse" { return "langfuse" }
    if n == "langsmith" { return "langsmith" }
    if n.hasPrefix("local") { return "local" }
    return "custom"
}

// MARK: - Model

/// One card: the key an agent presents, and the routing table behind it.
struct CardRecord: Identifiable, Equatable {
    var id: String
    var name: String
    var key: String
    var providers: [String]
    var traces: [String]
    /// Retired. Kept in the document, so this survives a relaunch and stops the token routing.
    var archived: Bool = false
}

/// The page's data.
///
/// Seeded with the prototype's two cards on purpose: they show both ends of a spend ramp and
/// both kinds of destination, which is the state this page exists to make readable. The
/// gateway's own cards replace the seed when this page is wired to it — `cards`, `archived`,
/// `add`, `update`, `archive`, `restore` and `delete` are the whole surface it needs.
@Observable
final class CardsModel {
    private(set) var all: [CardRecord]
    /// The card the flow just minted: the list opens on it rather than at the top.
    var revealID: String?

    init(all: [CardRecord]? = nil) {
        // The two cards the design draws are sample rows like every other page's: a capture
        // opens on a populated list, an install opens on nothing.
        self.all = all ?? (Sample.enabled ? CardsModel.seed : [])
    }

    /// The live cards: everything that routes, spends or is listed as current.
    var cards: [CardRecord] { all.filter { !$0.archived } }
    /// The retired ones, kept whole so they can be inspected or brought back.
    var archived: [CardRecord] { all.filter { $0.archived } }

    static func seeded() -> CardsModel { CardsModel() }

    func add(_ card: CardRecord) {
        // Adding a card the page already has is not adding a card. The flow's Create button
        // writes the document, the document's arrival reloads this list, and the flow then
        // adds the record it minted: whichever of those lands second used to insert a second
        // copy of one card, so a first run ended with the same card on the page twice.
        //
        // The key is the identity. Two cards cannot share one, and the id is the gateway's own
        // handle on the same record.
        if let index = all.firstIndex(where: { $0.id == card.id || $0.key == card.key }) {
            all[index] = card
        } else {
            all.insert(card, at: 0)
        }
        revealID = card.id
    }

    /// Swaps one card for another, by the id it had: a rotation writes a new record with a new
    /// id, so matching on the new one would find nothing.
    func replace(_ id: String, with card: CardRecord) {
        guard let index = all.firstIndex(where: { $0.id == id }) else { return }
        all[index] = card
    }

    func update(_ card: CardRecord) {
        // The gateway's answer carries its own id, so the record it replaces is found by the
        // name it was saved under when the id has not been written yet.
        if let index = all.firstIndex(where: { $0.id == card.id }) {
            all[index] = card
        } else if let index = all.firstIndex(where: { $0.name == card.name && $0.key == card.key }) {
            all[index] = card
        }
    }

    /// The gateway's cards, as the page draws them. Called whenever the document reloads, so a
    /// card written by an earlier session is on the page instead of only in the file.
    func load(
        _ cards: [GatewaySettings.Card],
        providers: [GatewaySettings.Provider],
        plan: (String) -> String? = { _ in nil }
    ) {
        // One choice per connection, by id. This deduplicated by slug, which hid every
        // second connection of the same vendor: a second custom endpoint, a second Codex
        // URL and a second Claude login were all collapsed into the one row that was already
        // there, so a card could never be scoped to the connection that was just added.
        // One builder for both pages: a subscription's second line is the plan with its
        // address, a key's is its last four characters, and neither repeats the name. The
        // plan is read from the gateway beside the document, which does not keep it.
        if Sample.enabled {
            providerChoices = CardsModel.seededProviderChoices
        } else {
            providerChoices = ProviderChoice.from(providers, plan: plan)
        }
        // The file stores provider ids and this page now says so: the mapping through the
        // vendor slug turned every saved card into a list of slugs the gateway never
        // matches, which is why a card's key authenticated and then reached nothing.
        // A card can name a connection that has since been deleted. That mention has no
        // row to switch off and no mark to draw, so it is dropped here as well as at the
        // gateway: the card draws what it can actually reach.
        // Nothing is dropped here. The gateway prunes a card when a connection is deleted,
        // so an id this panel does not recognise is a provider list that has not arrived yet
        // -- and filtering on it made a card lose the provider you had just switched on.
        let loaded = cards.map { card in
            CardRecord(
                id: card.id,
                name: card.name,
                key: card.token,
                providers: card.providers ?? [],
                traces: card.sinks ?? [],
                archived: card.archived ?? false
            )
        }
        all = loaded
    }

    /// Marks the record; the caller writes the same fact to the gateway. The page shows it
    /// immediately, and the document is what makes it true after a restart.
    func archive(_ id: String) { setArchived(id, true) }
    func restore(_ id: String) { setArchived(id, false) }
    private func setArchived(_ id: String, _ archived: Bool) {
        guard let index = all.firstIndex(where: { $0.id == id }) else { return }
        all[index].archived = archived
    }
    func delete(_ id: String) {
        all.removeAll { $0.id == id }
    }

    // MARK: Seed

    /// A card's virtual key: `me_` and 24 letters and digits, which is the shape the gateway
    /// mints in (`settings.NewCardToken`).
    ///
    /// The panel mints its own rather than asking, so a card exists the moment it is named, and
    /// both sides spell the key the same way so nobody has to know which one produced it.
    ///
    /// Letters and digits only. It was base64url, whose alphabet includes `_` and `-`, so a key
    /// read `me_89B3_Ed0r3cf` and looked like three parts when it was one; then hex, which fixed
    /// the alphabet and made the key 67 characters. 24 symbols of 62 is ~143 bits and 27
    /// characters, which is a key someone can read out.
    static func newKey() -> String {
        let alphabet = Array("ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789")
        var generator = SystemRandomNumberGenerator()
        // 62 does not divide 256, so the top of the byte range is drawn again rather than
        // biased toward A.
        func symbol() -> Character {
            while true {
                let byte = Int.random(in: 0...255)
                if byte < 248 { return alphabet[byte % alphabet.count] }
            }
        }
        return "me_" + String((0..<24).map { _ in symbol() })
    }

    /// The provider rows, in the order a person recognises them: every connected account,
    /// the same list the introduction flow's second page switches on. When this comes from
    /// the gateway it is that connection list, not a fixed pair — a card created during
    /// onboarding must open with all of its providers togglable here.
    /// The connections a card can be scoped to. It used to be the design's fixed pair, so on
    /// an install where the gateway knows Codex and Wes the card editor offered neither: the
    /// page said "No providers yet" while Connections listed two. `load` now fills it from
    /// the document, and the seed stays as the capture's reference set.
    static let seededProviderChoices: [ProviderChoice] = Connection.seed.map {
        ProviderChoice(id: $0.key, label: $0.name, mark: $0.key, detail: $0.accountLabel())
    }

    private(set) var providerChoices: [ProviderChoice] = Sample.enabled
        ? CardsModel.seededProviderChoices
        : []

    /// The trace sinks a card can route to. Empty on an install: a Laminar endpoint is a
    /// sample row like the cards above it, and a card that lists a collector the Connections
    /// page does not have is the panel telling you about something that is not there.
    static var endpoints: [TraceEndpoint] {
        guard Sample.enabled else { return [] }
        return [TraceEndpoint(id: "t2", name: "Laminar", url: "https://api.example.com")]
    }

    /// The line under a provider: the plan with the account it belongs to, or the key's
    /// name for a pasted credential, and the provider's own name when nothing is connected.
    /// The second line of a provider row: the plan with its account, or the key's name.
    func accountLabel(for provider: String) -> String {
        if let choice = providerChoices.first(where: { $0.id == provider }) {
            return choice.detail
        }
        return Connection.seed.first { $0.key == provider }?.accountLabel() ?? provider
    }

    private static let seed: [CardRecord] = [
        CardRecord(
            id: "c1",
            name: "Production",
            key: "me_9f4c2a7be1d05386c4b7f2a91e6d0c58",
            providers: ["claude", "openrouter"],
            traces: ["t2"]
        ),
        CardRecord(
            id: "c2",
            name: "Staging",
            key: "me_3ab81c6f0e94d275b1a70c39f8e2d641",
            providers: ["openrouter"],
            traces: []
        ),
    ]
}

/// One connection a card may be scoped to, by the provider id the gateway stores.
///
/// The id is the connection, not the vendor slug. A card's provider list is matched against
/// provider ids on the request path, so a list of slugs scoped a card to nothing: the key
/// authenticated, then every model came back refused. Two custom endpoints and two Claude
/// logins are four choices here for the same reason — they are four upstreams.
struct ProviderChoice: Identifiable, Equatable {
    var id: String
    var label: String
    /// The provider slug, for the mark. A custom endpoint has no vendor mark of its own.
    var mark: String
    /// The plan with its account, or the key's name: the second line of the row.
    var detail: String

    /// One choice per connection, by id. This mapping lives here rather than in a page
    /// because two pages draw it: the Cards page and the flow's Create your Card, which used
    /// to fall back to a fixed reference set and offer providers the install does not have.
    static func from(
        _ providers: [GatewaySettings.Provider],
        plan: (String) -> String? = { _ in nil }
    ) -> [ProviderChoice] {
        // One row per connection, keyed by its id. The same connection reached this list twice
        // once and the card offered "Passy" beside itself, which reads as two accounts being
        // spent when there is one.
        var seen = Set<String>()
        let unique = providers.filter { seen.insert($0.id).inserted }
        return unique.map { provider in
            let account = (provider.account ?? "").trimmingCharacters(in: .whitespaces)
            let tail = (provider.tail ?? "").trimmingCharacters(in: .whitespaces)
            let stored = (provider.plan ?? "").trimmingCharacters(in: .whitespaces)
            let read = (plan(provider.id) ?? plan(provider.kind) ?? "")
                .trimmingCharacters(in: .whitespaces)
            let tier = stored.isEmpty ? read : stored
            let detail: String
            if !account.isEmpty {
                // The plan first, the address after: "Pro (me@example.com)", the same line
                // the Utility page draws. A subscription with no plan yet still says whose.
                detail = tier.isEmpty
                    ? account
                    : "\(tier.prefix(1).uppercased() + tier.dropFirst()) (\(account))"
            } else if !tail.isEmpty {
                // The hidden characters, then the four that show. The word "key" named the
                // shape of the credential, not whose it is, and the row already leads with
                // the connection.
                detail = "••••" + tail
            } else {
                detail = provider.auth == "oauth" ? "Subscription" : "Per-usage"
            }
            return ProviderChoice(id: provider.id, label: provider.name, mark: provider.kind, detail: detail)
        }
    }
}

struct TraceEndpoint: Identifiable {
    var id: String
    var name: String
    var url: String

    /// The URL without its scheme: the row reads as a host, not as a transport.
    var displayURL: String {
        url.replacingOccurrences(of: "^https?://", with: "", options: .regularExpression)
    }
}

