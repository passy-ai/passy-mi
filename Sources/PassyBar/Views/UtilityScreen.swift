import SwiftUI

/// Utility: every limit you can set, with the money behind it, on one page.
///
/// Ported from `docs/utility.md` and `UtilityTab` / `SpendBreakdown` / `ProviderRow` /
/// `WindowLine` / `SplitGauge` / `BudgetLine` in `components/PassyBar.tsx`. Three ideas carry
/// the page:
///
/// 1. **It is a list of caps, not a report.** One row per connected account, then one per live
///    card. A model is never a row: a model name is not a limit you can set, it is a slice of
///    one, so it appears only inside a bar.
/// 2. **Two clocks, and neither is a limit's.** The ring answers "where did the spend go" and
///    takes a window of its own (Today, This week, All-time). Every limit below reports the
///    window its vendor gives it (session, week, month), and no range can move that: a plan's
///    reset is the vendor's fact, not a filter. The facets are card, provider and model
///    because a limit has no other axis.
/// 3. **A bar has two states.** At rest it is one tone from the meter ramp; on hover it becomes
///    the models that spent it, each in its own colour, with a card naming them. Expanding a
///    row pins those colours so the answer does not vanish when the pointer leaves.
///
/// The web page's known defects are not ported: arrange mode keeps the row's 8pt padding
/// (§9.1, which clipped every mark 3px past the panel edge), and the month's tooltip derives
/// its spend from the models it lists rather than carrying a formatted string (§9.5).
struct UtilityScreen: View {
    @Environment(\.passyTheme) private var theme

    @State private var model: UtilityModel
    @FocusState private var focused: Bool

    /// Whether any provider is connected. The difference between "nothing is connected" and
    /// "nothing here has a limit yet" is two different pieces of advice, and the page used to
    /// give the first one either way.
    private let hasProviders: Bool
    /// The page the sentence sends you to. Limits come from what is connected, so that page
    /// is Connections.
    private let onOpenConnections: () -> Void

    init(
        hasProviders: Bool = true,
        onOpenConnections: @escaping () -> Void = {},
        query: String = "",
        contributions: ((UsageRange) -> [UtilityContribution])? = nil,
        rows: ((UsageRange) -> [UtilityRow])? = nil,
        open: String? = nil,
        cut: String? = nil,
        range: String? = nil,
        onRange: ((UsageRange) -> Void)? = nil,
        arranging: Bool = false,
        hovered: String? = nil,
        drag: String? = nil,
        tip: String? = nil,
        cap: String? = nil,
        card: String? = nil,
        model: String? = nil
    ) {
        let made = UtilityModel(
            query: query,
            open: open,
            cut: cut,
            arranging: arranging,
            hovered: hovered,
            tip: tip,
            cap: cap,
            card: card,
            model: model,
            range: range,
            liveContributions: [],
            liveRows: []
        )
        made.contributionsProvider = contributions
        made.rowsProvider = rows
        made.onRangeChange = onRange
        if let drag {
            made.dragId = drag
            _dragOffset = State(initialValue: 22)
        }
        self.hasProviders = hasProviders
        self.onOpenConnections = onOpenConnections
        _model = State(initialValue: made)
    }
    @State private var rowFrames: [String: CGRect] = [:]
    @State private var dragMoved = false
    /// How far the row under the finger has travelled. The row follows the pointer rather
    /// than waiting for the drop: a grip that does nothing until release reads as broken.
    @State private var dragOffset: CGFloat = 0

    var body: some View {
        Perf.time("utility.body") { page }
    }

    private var page: some View {
        // A little air under the spend card: the first limit belongs to the list, not to the
        // instrument above it, and 4pt read as one block.
        VStack(alignment: .leading, spacing: 8) {
            field

            // The card's ring tip hangs down over the first limits, and a sibling drawn later
            // paints later: while a slice is lit, the card is the top layer.
            SpendCard(model: model, hasProviders: hasProviders)
                // Always above the limits: an open chip menu is drawn inside the card, so a
                // preference that arrives a frame late let the ring and rows print through it.
                // The card is at the top of the page, so lifting it permanently costs nothing.
                .zIndex(5)

            if model.shownRows.isEmpty {
                // A filter that matches nothing is not an empty install: saying "nothing
                // connected yet" under filters that are switched on is a lie about the one
                // thing the page is for.
                if model.isFiltered {
                    noResults
                } else {
                    emptyConnections
                }
            } else {
                limits
            }
        }
        .coordinateSpace(name: "utility")
        .onPreferenceChange(RowFrameKey.self) { rowFrames = $0 }
        .onAppear { model.commitOrderIfNeeded() }
    }

    // MARK: The field

    /// The same search well the Usage page uses. On this page the row is a connection or a
    /// card, so the things it can be found by are the connection, the card, the account line,
    /// a quota window, or a model those windows list.
    ///
    /// Full width, but inset by the card's own horizontal step: the filter row below and
    /// the ring card both sit six points in from the page gutter on each side, so a field
    /// flush with the gutter overhung them on the left and looked wider than the page it
    /// belonged to.
    private static let fieldInset: CGFloat = 6

    private var field: some View {
        HStack(spacing: 7) {
            PageGlyph(symbol: "magnifyingglass", size: 12, weight: .medium)
                .foregroundStyle(PageStyle.ink(theme).opacity(model.query.isEmpty ? 0.34 : 0.55))

            TextField(
                "",
                text: $model.query,
                prompt: Text("Search by connection, card, window or model")
                    .foregroundStyle(PageStyle.ink(theme).opacity(0.36))
            )
            .textFieldStyle(.plain)
            .font(.system(size: 12))
            .foregroundStyle(PageStyle.ink(theme))
            .focused($focused)
            .onExitCommand { model.query = "" }
            .onSubmit { focused = false }

            if !model.query.isEmpty {
                Button { model.query = "" } label: {
                    PageGlyph(symbol: "xmark.circle.fill", size: 9.5)
                        .foregroundStyle(PageStyle.ink(theme).opacity(0.38))
                }
                .buttonStyle(.plain)
                .help("Clear search")
            }
        }
        .padding(.horizontal, 9)
        .frame(height: PageRowMetrics.control)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 9, style: .continuous))
        .overlay {
            RoundedRectangle(cornerRadius: 9, style: .continuous)
                .strokeBorder(PageStyle.ink(theme).opacity(0.06), lineWidth: 0.5)
        }
        .contentShape(Rectangle())
        .onTapGesture { focused = true }
        .padding(.horizontal, Self.fieldInset)
    }

    // MARK: Rows

    private var limits: some View {
        VStack(spacing: 0) {
            ForEach(Array(model.orderedRows.enumerated()), id: \.element.id) { index, row in
                if index > 0 {
                    Rectangle()
                        .fill(PageStyle.rule(theme))
                        .frame(height: 1)
                }
                limitRow(row)
                    // Half the pull-up the first row used to have. None left the list looking
                    // detached from the ring; all of it put the hover fill flush against the
                    // card. Half keeps the list attached and still leaves the fill air.
                    .padding(.top, index == 0 ? -4 : 0)
            }
        }
        // The rows sit a little in from the spend card, not inside it by three gutters.
        //
        // The page's ten, this one's six and the row's own eight put a name 27pt from the
        // panel's edge while the card above it began at 16, which read as a narrower list than
        // the object it belongs to. Flush to the card's edge was the other extreme: the list
        // then had no edge of its own. Halfway keeps the two lined up without making the rows
        // look like they grew out of the card.
        .padding(.horizontal, 4)
        .padding(.top, -4)
    }

    private func limitRow(_ row: UtilityRow) -> some View {
        // The row's highlight reaches past the text on both sides and the words do not move:
        // `-mx-2`/`px-2` cancel, so only the fill grows. Arranging keeps the same 8pt — the
        // prototype dropped it to `px-0` and clipped every mark 3px outside the panel.
        UtilityLimitRow(
            row: row,
            model: model,
            dragging: model.dragId == row.id,
            onGripChanged: { value in
                dragMoved = true
                if model.dragId != row.id { model.dragId = row.id }
                dragOffset = value.translation.height
                model.dropTarget = dropTarget(for: value.location.y, dragging: row.id)
            },
            onGripEnded: { _ in
                withAnimation(.easeOut(duration: 0.18)) {
                    if let drop = model.dropTarget {
                        model.place(row.id, drop.target, after: drop.after)
                    }
                    dragOffset = 0
                }
                model.dragId = nil
                model.dropTarget = nil
                // A finished drag must not open the row it moved.
                DispatchQueue.main.asyncAfter(deadline: .now() + 0.05) { dragMoved = false }
            },
            onSignIn: onOpenConnections
        )
            // The lifted row travels with the pointer and floats above its neighbours; the
            // order is committed once, on release, so nothing shuffles under the finger.
            .offset(y: model.dragId == row.id ? dragOffset : 0)
            .shadow(
                color: .black.opacity(model.dragId == row.id ? 0.16 : 0),
                radius: 7,
                y: 3
            )
            .padding(.vertical, 4)
            .contentShape(Rectangle())
            .onTapGesture {
                guard !dragMoved else { return }
                model.toggleOpen(row.id)
            }
            .opacity(model.arranging && model.hidden.contains(row.id) ? 0.4 : 1)
            .background(
                GeometryReader { proxy in
                    Color.clear.preference(
                        key: RowFrameKey.self,
                        value: [row.id: proxy.frame(in: .named("utility"))]
                    )
                }
            )
            .background(
                model.dragId == row.id ? PageStyle.fill(theme) : .clear,
                in: RoundedRectangle(cornerRadius: 8, style: .continuous)
            )
            // An open card crosses into the next row, so its row is drawn after its
            // neighbours. A drag outranks it: the lifted row belongs over everything.
            .zIndex(
                model.dragId == row.id
                    ? 2
                    : (model.shownTip?.hasPrefix(row.id + ":") == true ? 1 : 0)
            )
    }

    private func dropTarget(for y: CGFloat, dragging id: String) -> UtilityModel.Drop? {
        let candidates = rowFrames.filter { $0.key != id }
        guard !candidates.isEmpty else { return nil }
        let hit = candidates.min { abs($0.value.midY - y) < abs($1.value.midY - y) }
        guard let hit else { return nil }
        return .init(target: hit.key, after: y > hit.value.midY)
    }

    /// One line, where the rows would be. Short on purpose: the chips above it already say
    /// what was asked for.
    private var noResults: some View {
        Text("No results.")
            .font(.system(size: 11.5))
            .foregroundStyle(PageStyle.muted(theme))
            .frame(maxWidth: .infinity)
            .padding(.vertical, 24)
    }

    /// One line and a link, in the Models page's own recipe: the sentence says the state, the
    /// link is the way out of it. A machine with four providers connected was being told
    /// "nothing connected yet", which is the one thing it could check for itself.
    private var emptyConnections: some View {
        HStack(spacing: 4) {
            Text(hasProviders ? "No limits yet." : "No providers yet.")
            Button(hasProviders ? "Connections" : "Connect one") { onOpenConnections() }
                .buttonStyle(.plain)
                .foregroundStyle(PageStyle.ink(theme).opacity(0.85))
                .underline()
                .help(hasProviders ? "Open Connections" : "Connect a provider")
        }
        .font(.system(size: 11))
        .foregroundStyle(PageStyle.muted(theme))
        .frame(maxWidth: .infinity)
        .padding(.vertical, 24)
    }
}

/// The rows' frames, so the drag can decide what it is over by hit-testing the point rather
/// than the view under the finger — the web page's `elementFromPoint` had to, because the
/// press starts inside the row's own button.
private struct RowFrameKey: PreferenceKey {
    static var defaultValue: [String: CGRect] = [:]
    static func reduce(value: inout [String: CGRect], nextValue: () -> [String: CGRect]) {
        value.merge(nextValue()) { _, new in new }
    }
}

// MARK: - The spend card

private struct SpendCard: View {
    @Environment(\.passyTheme) private var theme
    var model: UtilityModel
    /// With nothing connected there is no spend to have made, so the sentence names the
    /// smaller fact: no requests yet.
    var hasProviders = true

    var body: some View {
        Perf.time("utility.card") { card }
    }

    private var card: some View {
        VStack(alignment: .leading, spacing: 8) {
            filters
                .liftsOpenChipMenu()
                // The ring below is a sibling, so a menu that is merely inside the lifted row
                // still needs to outrank it from the frame it opens.
                .zIndex(5)

            HStack(alignment: .top, spacing: 12) {
                UtilityRing(model: model)

                if model.slices.isEmpty {
                    // The whole instrument stays: card, ring, hole, column. Only the content
                    // inside it is empty, so a filter that excludes everything does not make
                    // the page jump or the ring look broken.
                    HStack(spacing: 0) {
                        // Two different empty pages wear the same instrument: a filter that
                        // excludes everything, and a machine with nothing connected yet.
                        Text(model.isFiltered
                             ? "No results."
                             : (hasProviders ? "No spend yet" : "No requests yet"))
                            .font(.system(size: 11.5))
                            .foregroundStyle(PageStyle.muted(theme))
                            .fixedSize(horizontal: false, vertical: true)
                        Spacer(minLength: 0)
                    }
                    .frame(minHeight: 101, alignment: .leading)
                } else {
                    sliceList
                }
            }
            .padding(.horizontal, 8)
            .padding(.vertical, 12)
            .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 14, style: .continuous))
            // The card is an object on the page, not the page. Two points inside the rows'
            // gutter was not enough to say so: it still ran edge to edge and read as a band
            // across the panel. Six keeps it a separate object while matching the rows'
            // gutter, since the two have to line up down the page.
            .padding(.horizontal, 6)
            .id(PageScrollAnchor.content(for: .active))
        }
        .scrollTargetLayout()
    }

    private var filters: some View {
        HStack(spacing: 3) {
            // The ring's window, and the first chip on the row because it is what every
            // figure beside it is read in. No counts: a chip row of numbers that mean nothing
            // is a row of numbers.
            PageModeChip(
                title: model.range.rawValue,
                counts: [:],
                options: UsageRange.allCases.map(\.rawValue),
                glyph: nil,
                compact: true,
                onChange: { value in
                    guard let next = UsageRange(rawValue: value) else { return }
                    // The slices are keyed by model, and a new window is a new list: a
                    // highlighted slice that is not in it would dim the whole column.
                    model.dismissPopup()
                    model.range = next
                }
            )
            // No counts on these chips. A row of four chips each printing "1" is a row of
            // numbers that says nothing: the list underneath is the count.
            PageFilterChip(label: "Card", values: model.cardSel, options: model.cardOptions, compact: true) {
                model.cardSel = $0
            }
            PageFilterChip(label: "Provider", values: model.providerSel, options: model.providerOptions, compact: true) {
                model.providerSel = $0
            }
            PageFilterChip(label: "Model", values: model.modelSel, options: model.modelOptions, compact: true) {
                model.modelSel = $0
            }

            // The cut chip sits beside the filters it belongs with, not at the far edge. The
            // spacer used to come before it, which left a stretch of empty toolbar between
            // the Model filter and the cut and made the two look unrelated.
            // The cut chip carries a pie, not a funnel: it changes how the ring is cut, it
            // does not filter. Model is first because the ring answers "where did the tokens
            // go", and a model is the answer that needs no other page to act on.
            PageModeChip(
                title: model.cut.rawValue,
                counts: [:],
                options: UtilityCut.allCases.map(\.rawValue),
                glyph: "chart.pie.fill",
                compact: true,
                onChange: { value in
                    // A new cut is a new list: the row the pointer was over is not in it.
                    model.dismissPopup()
                    model.cut = UtilityCut(rawValue: value) ?? .model
                }
            )

            Spacer(minLength: 0)

            arrangeChip
        }
        // The same six the card and the limit rows carry, so the first chip and the eye
        // land on the card's own edges instead of overhanging them by a chip's radius.
        .padding(.horizontal, 6)
    }

    /// An eye, not a pencil: what the mode does is hide limits, so the glyph is a closed eye
    /// while the mode is off and an open one while the eyes on the rows are showing.
    private var arrangeChip: some View {
        Button {
            model.arranging.toggle()
        } label: {
            PageGlyph(
                symbol: model.arranging ? "eye" : "eye.slash",
                size: 12,
                weight: .semibold
            )
            .foregroundStyle(model.arranging ? PageStyle.ink(theme) : PageStyle.ink(theme).opacity(0.6))
            // 26 wide to the chips' 8pt of side padding, 30 tall to the chips' own
            // height: a square eye sat 4pt shorter than the row it belongs to.
            .frame(width: 26, height: PageRowMetrics.control)
            .background(
                model.arranging ? PageStyle.ink(theme).opacity(0.09) : PageStyle.chip(theme),
                in: RoundedRectangle(cornerRadius: 10, style: .continuous)
            )
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        // A header row's chips never shrink: the facets hold their width, so a square that
        // could be squeezed must say it cannot, or it turns into an oval at the end.
        .fixedSize()
        .help(model.arranging ? "Done arranging limits" : "Hide or reorder limits")
    }

    private func binding(_ path: ReferenceWritableKeyPath<UtilityModel, Set<String>>) -> Binding<Set<String>> {
        Binding(get: { model[keyPath: path] }, set: { model[keyPath: path] = $0 })
    }

    /// The list beside the ring **is the ring, named**: the same slices, in the same colours,
    /// in the same order, with the shares the arcs were drawn from. Pointing at a row lights
    /// its arc; pointing at an arc lights its row.
    /// One id, resolved once: a highlight that names nothing must light nothing, or a stale
    /// id would dim the whole column while no arc is lit.
    private var hoveredId: String? {
        model.slices.first { $0.id == model.hoveredSlice }?.id
    }

    private var sliceList: some View {
        // Five rows under the ring, the rest behind the scroll. The card is an object on the
        // page: it takes a fixed height and does not grow, however many models are in the ring.
        return ScrollView(.vertical, showsIndicators: true) {
            VStack(alignment: .leading, spacing: 2) {
                ForEach(model.slices) { slice in
                    let lit = hoveredId == slice.id
                    let dim = hoveredId != nil && !lit
                    Button {
                        model.requestSliceLegend(slice.id, !lit)
                    } label: {
                        // Centre, not baseline: a 7pt square pinned to a baseline sits a
                        // little high, and the label read as floating above its own colour.
                        HStack(alignment: .center, spacing: 4) {
                            RoundedRectangle(cornerRadius: 2, style: .continuous)
                                .fill(slice.colour)
                                .frame(width: 7, height: 7)
                            // One line, cut in the middle. A wrapped label made the legend
                            // jump between three rows and five depending on which model
                            // answered, and "claude-haiku-4-5-20251001" broke after the
                            // fourth hyphen. Middle rather than tail keeps both ends that
                            // tell slices apart: the product on the left, the account or
                            // the model version on the right.
                            Text(slice.label)
                                .font(.system(size: 11))
                                .foregroundStyle(PageStyle.ink(theme))
                                .lineLimit(1)
                                .truncationMode(.middle)
                            Spacer(minLength: 4)
                            Text(UFmt.compact(slice.tokens))
                                .font(.system(size: 11))
                                .monospacedDigit()
                                .foregroundStyle(PageStyle.muted(theme))
                                .lineLimit(1)
                                .fixedSize()
                                .frame(width: 54, alignment: .trailing)
                            Text("\(slice.share)%")
                                .font(.system(size: 11))
                                .monospacedDigit()
                                .foregroundStyle(PageStyle.muted(theme))
                                .lineLimit(1)
                                .fixedSize()
                                .frame(width: 28, alignment: .trailing)
                                // The token column is right-aligned against this one, and
                                // four points of spacing read as one number: a slice with 97
                                // tokens and all of the spend printed "97100%".
                                .padding(.leading, 6)
                        }
                        .padding(.horizontal, 4)
                        .padding(.vertical, 2)
                        .background(
                            lit ? PageStyle.card(theme) : .clear,
                            in: RoundedRectangle(cornerRadius: 4, style: .continuous)
                        )
                        .opacity(dim ? 0.55 : 1)
                        .contentShape(Rectangle())
                    }
                    .buttonStyle(.plain)
                    .onHover { inside in
                        model.requestSliceLegend(slice.id, inside)
                    }
                }
            }
        }
        // Five rows of nineteen points: the list is a fixed window into the ring, not the
        // thing that sets the card's size. Seven rows made the card taller than the ring it
        // is describing, which is the growth this window exists to prevent.
        .frame(height: 96)
        .frame(maxWidth: .infinity, alignment: .leading)
    }
}

/// A one-slot cache for something derived from the ledger.
private final class PaletteMemo {
    private var key: Int?
    private var value: [String: Color] = [:]

    func read(_ key: Int, build: () -> [String: Color]) -> [String: Color] {
        if self.key == key { return value }
        let built = build()
        self.key = key
        self.value = built
        return built
    }
}

// MARK: - The ring

private struct UtilityRing: View {
    @Environment(\.passyTheme) private var theme
    var model: UtilityModel
    /// The arc whose source was last requested. Kept here rather than read back from the
    /// gate because the arc can be pending behind another card, and its exit still has to
    /// cancel that request.
    @State private var arcSlice: String?

    /// 110pt of box around a ring that is fatter than it used to be: the instrument was
    /// taking a third of the card for the same information, so the box shrinks while the
    /// stroke grows — the ring reads as one mark instead of a thin circle in space.
    private static let side: CGFloat = 110
    private static let radius: CGFloat = 49

    private var hovered: UtilitySlice? {
        guard let id = model.hoveredSlice else { return nil }
        return model.slices.first { $0.id == id }
    }

    var body: some View {
        ZStack {
            // The track is always drawn. It was dropped on an empty page to avoid a grey
            // disc, and the result read as a missing instrument: the card had a hole of
            // blank space where the donut belongs, and "0 tokens" floating in it. An empty
            // ring is the honest shape of zero, and it says the instrument exists.
            Circle()
                .stroke(PageStyle.track(theme), lineWidth: 8)
                .padding(Self.side / 2 - Self.radius)

            ForEach(model.slices) { slice in
                let lit = hovered?.id == slice.id
                let dim = hovered != nil && !lit
                Circle()
                    .trim(from: slice.start, to: slice.end)
                    .stroke(
                        slice.colour,
                        style: StrokeStyle(
                            lineWidth: lit ? 10.5 : 8,
                            lineCap: .round
                        )
                    )
                    .rotationEffect(.degrees(-90))
                    .padding(Self.side / 2 - Self.radius)
                    .opacity(dim ? 0.3 : 1)
            }

            // The hole is where the totals live, so the ring needs no title: volume in the
            // large type, money in the line under it.
            VStack(spacing: 6) {
                Text(UFmt.compact(hovered?.tokens ?? model.slices.reduce(0) { $0 + $1.tokens }))
                    .font(.system(size: 17, weight: .medium))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.ink(theme))
                // Money under the volume, unless there is none to know: a plan whose tokens
                // carry no published price is not a plan that cost nothing, and "$0.00" over
                // 55K tokens is the page contradicting itself.
                let money = hovered?.usd ?? model.slices.reduce(0) { $0 + $1.usd }
                // Three states, not two: nothing served is "no spend", tokens with no
                // published price are "not priced", and anything else is the figure.
                //
                // The headline is rounded to the nearest cent, like the Usage page's strip:
                // rounding this one up printed $0.25 over a ledger the next page called
                // $0.24, and two pages describing one machine must not disagree by a cent.
                Text(
                    model.slices.isEmpty ? "no spend"
                        : (money <= 0 ? "not priced" : UsageFormat.usd2(money))
                )
                    .font(.system(size: 10))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.muted(theme))
            }
            .allowsHitTesting(false)
        }
        .frame(width: Self.side, height: Self.side)
        // One animation for the instrument. It sat on each of the seventeen arcs, which meant
        // seventeen animated transactions per render for a highlight that only ever changes
        // once: the ring was the most expensive view on the page for no gain.
        .animation(.easeOut(duration: 0.15), value: hovered?.id)
        // Hit-testing by angle rather than by shape: the arcs are 6pt wide, and a stack of
        // stroked circles leaves the gaps between them unclickable — which is exactly where a
        // pointer lands when it aims at a boundary.
        .onContinuousHover { phase in
            switch phase {
            case let .active(point):
                let next = slice(at: point)?.id
                guard next != arcSlice else { return }
                let old = arcSlice
                arcSlice = next
                if let next {
                    model.requestSliceArc(next, true)
                }
                if let old, old != next {
                    model.requestSliceArc(old, false)
                }
            case .ended:
                if let old = arcSlice {
                    model.requestSliceArc(old, false)
                }
                arcSlice = nil
            }
        }
        .overlay(alignment: .topLeading) {
            // Same rule as the bar's card: drawn unconditionally, so its guide is the one
            // that positions it.
            ringTip(hovered ?? model.slices.first ?? UtilitySlice(
                id: "", label: "", colour: .clear, tokens: 0, usd: 0, share: 0, start: 0, end: 0
            ))
            .alignmentGuide(.top) { $0[.top] - (Self.side + 6) }
            .opacity(hovered == nil ? 0 : 1)
            .allowsHitTesting(false)
            .zIndex(4)
        }
    }

    private func ringTip(_ slice: UtilitySlice) -> some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 6) {
                RoundedRectangle(cornerRadius: 2, style: .continuous)
                    .fill(slice.colour)
                    .frame(width: 6, height: 6)
                Text(slice.label)
                    .font(.system(size: 11))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                Spacer(minLength: 4)
                Text("\(slice.share)%")
                    .font(.system(size: 10))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.muted(theme))
            }
            // Volume first, money second, in that order: the ring's hole above this card reads
            // "1.74M" over "$0.24", and every row on the page puts the tokens before the money.
            // The card reversed it, so the same two figures appeared one way in the instrument
            // and the other way in the card that explains it.
            tipLine("tokens", UFmt.compact(slice.tokens))
                .padding(.top, 6)
            tipLine("spend", UsageFormat.usd2(slice.usd))
                .padding(.top, 2)
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        .frame(width: 168, alignment: .leading)
        .background(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .fill(PageStyle.solidCard(theme))
                .shadow(color: .black.opacity(0.28), radius: 15, x: 0, y: 10)
        )
        .overlay(
            RoundedRectangle(cornerRadius: 10, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 1)
        )
    }

    private func tipLine(_ label: String, _ value: String) -> some View {
        HStack(spacing: 0) {
            Text(label)
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
            Spacer(minLength: 0)
            Text(value)
                .font(.system(size: 10))
                .monospacedDigit()
                .foregroundStyle(PageStyle.ink(theme))
        }
    }

    /// Which slice the pointer is on, from its angle. The arcs are drawn from 12 o'clock
    /// clockwise, so the same arithmetic names them.
    private func slice(at point: CGPoint) -> UtilitySlice? {
        let dx = point.x - Self.side / 2
        let dy = point.y - Self.side / 2
        let distance = (dx * dx + dy * dy).squareRoot()
        guard distance > Self.radius - 10, distance < Self.radius + 10 else { return nil }
        var angle = atan2(dx, -dy)
        if angle < 0 { angle += 2 * .pi }
        let fraction = angle / (2 * .pi)
        return model.slices.first { fraction >= $0.start && fraction < $0.end }
            ?? (fraction >= 0.999 ? model.slices.last : nil)
    }
}

// MARK: - A limit row

private struct UtilityLimitRow: View {
    @Environment(\.passyTheme) private var theme
    var row: UtilityRow
    var model: UtilityModel
    var dragging = false
    /// The grip's gesture, owned by the page: the row draws the handle, the page owns the
    /// order.
    var onGripChanged: ((DragGesture.Value) -> Void)?
    var onGripEnded: ((DragGesture.Value) -> Void)?
    /// Where a dead login is repaired. The page supplies it, because it is the page that knows
    /// which tab holds the Connections flow.
    var onSignIn: (() -> Void)?

    @State private var hovering = false

    private var open: Bool { model.open.contains(row.id) }
    private var canExpand: Bool { !row.windows.isEmpty }
    /// The vendor already draws a month, so the ledger's thirty days would be the second line
    /// on one row both called "Month". The vendor's own allowance is the one that answers for
    /// the period; the ledger's month is drawn on the rows that have no month window.
    private var drawsMonth: Bool { row.windows.contains { $0.span >= 28 * 1_440 } }
    private var hasActions: Bool { model.arranging }
    /// A row with neither windows nor a balance stays inert under the pointer: a fill there
    /// promises a click that is not in the row.
    private var lit: Bool { canExpand || showsBalance || signIn }

    /// A balance is drawn only when there is something to put in it.
    ///
    /// An unread plan suppresses the line entirely, so the row cannot say "0%" and "the login
    /// expired" at once. A row that has the vendor's own windows drops it too: those windows are
    /// the subscription's answer, and a second line about the same month under them read as a
    /// duplicate. A cap the person actually set still gets its line, because throwing away a
    /// limit they typed would be worse than the noise.
    private var showsBalance: Bool {
        guard row.error == nil, let cap = model.cap(for: row) else { return false }
        if row.windows.isEmpty { return true }
        return cap.limit != nil
    }

    /// Whether the error is about a login the person can renew, rather than about a vendor
    /// that refused for another reason. Guessing wrong here offers a button that cannot help,
    /// so the words are matched literally.
    private var signIn: Bool {
        guard let error = row.error?.lowercased() else { return false }
        return error.contains("not signed in")
            || error.contains("expired")
            || error.contains("invalid_grant")
            || (error.contains("no ") && error.contains("login"))
    }

    var body: some View {
        // Centred only when the row carries nothing but a name: with a balance beside it the
        // two columns hang from the top, the way a row with windows does.
        HStack(alignment: canExpand || showsBalance || row.error != nil ? .top : .center, spacing: 16) {
            nameColumn

            VStack(alignment: .leading, spacing: 10) {
                ForEach(row.windows) { window in
                    UtilityWindowLine(
                        window: window,
                        pinned: open,
                        cardOpen: model.hoveredTip == "\(row.id):\(window.id)",
                        preview: model.previewTip == "\(row.id):\(window.id)",
                        palette: model.palette,
                        onTipOpen: { inside in
                            model.requestPopup("\(row.id):\(window.id)", inside)
                        }
                    )
                    // The card crosses the line below this one, so this line is drawn after it.
                    .zIndex(model.shownTip == "\(row.id):\(window.id)" ? 1 : 0)
                }

                // No vendor sentence here. It sits on the row's own line above, where
                // "Key expired" already goes: the figures column is for gauges, and a
                // paragraph standing in for a bar read as a different kind of row.

                // Expanding a row reveals the month, and nothing else: it is the provider's,
                // not a window's. Only when it has something to say. A month with no spend and
                // no cap behind it drew "$0.00" and no bar, which read as a window that had
                // failed to render: opening Antigravity added a line about nothing.
                // Every row that has a month draws it when it opens, including a month with
                // nothing in it: the line says "no spend" and its card says why. Suppressing an
                // empty month made opening a weekly-only row look like a click that did
                // nothing, on the one row whose whole allowance is that week.
                if open, let month = row.month, !drawsMonth {
                    UtilityMonthLine(month: month, rowID: row.id, model: model)
                        .zIndex(model.shownTip == "\(row.id):month" ? 1 : 0)
                }

                if row.pending {
                    Text("Limits not reported yet")
                        .font(.system(size: 10.5))
                        .foregroundStyle(PageStyle.muted(theme))
                }

                // A card or a usage key has no windows to expand, so its balance sits here,
                // beside the name rather than under it. A subscription's month is revealed by
                // opening the row instead.
                if showsBalance, let cap = model.cap(for: row) {
                    UtilityBalanceLine(
                        row: row,
                        cap: cap,
                        model: model,
                        preview: model.previewTip == "\(row.id):balance",
                        editorOpen: model.previewCap == row.id
                    )
                    .zIndex(model.shownTip == "\(row.id):balance" ? 1 : 0)
                }

                // The fix lives in the row that reports the problem. The sign-in itself is the
                // Connections flow, which owns the browser prompt and the session it polls, so
                // the button goes there rather than duplicating half of it here.
                if signIn {
                    HStack(spacing: 0) {
                        Spacer(minLength: 0)
                        PageButton(title: "Sign in", weight: .ghost) {
                            onSignIn?()
                        }
                    }
                }
            }
            .padding(.trailing, 2)
            .frame(maxWidth: .infinity, alignment: .leading)
        }
        // The row's own bearing: enough for the hover fill to round inside the list, little
        // enough that the mark does not sit in again.
        .padding(.horizontal, 7)
        .padding(.vertical, 8)
        .background(
            hovering && lit ? PageStyle.fill(theme) : .clear,
            in: RoundedRectangle(cornerRadius: 8, style: .continuous)
        )
        .onHover { hovering = $0 }
    }

    /// The line under the name: what this connection is, or why it is not answering.
    ///
    /// A failed read is a fact about the connection, the same kind as "Key expired" — which
    /// the gateway already reports on this line — so it belongs here. It used to take the
    /// place of the gauges, and every other row puts a gauge there: an error standing where a
    /// bar should be read as a different sort of answer rather than as the same row saying
    /// something went wrong.
    private var subLine: String {
        if let error = row.error, !error.isEmpty { return error }
        return row.plan
    }

    /// The name column is a fixed measure built for the longest name, and it grows by exactly
    /// the width of the arranging controls — the figures beside it are measured to the pixel.
    private var nameColumn: some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack(spacing: 2) {
                mark
                Text(row.name)
                    .font(.system(size: PageRowMetrics.name))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
            }

            if !subLine.isEmpty || hasActions {
                HStack(spacing: 6) {
                    if !subLine.isEmpty {
                        // A masked key is the cards page's own form, drawn its own way: the
                        // dots at the detail size read as dust, so they take the step up the
                        // cards page gives them and the four characters keep the small one.
                        if subLine.hasPrefix("••••") {
                            HStack(spacing: 0) {
                                Text("••••")
                                    .font(.system(size: PageRowMetrics.detail + 2.5))
                                Text(String(subLine.dropFirst(4)))
                                    .font(.system(size: PageRowMetrics.detail))
                            }
                            .foregroundStyle(PageStyle.muted(theme))
                            .lineLimit(1)
                        } else {
                            Text(subLine)
                                .font(.system(size: PageRowMetrics.detail))
                                .foregroundStyle(PageStyle.muted(theme))
                                .lineLimit(1)
                                // Tail: "Pro (an.add...example.com)" broke the address in the
                                // middle and kept a fragment of both ends. A name cut at its
                                // end still reads as the name.
                                .truncationMode(.tail)
                        }
                    }
                    if hasActions { actions }
                }
            }

        }
        // Wide enough for "Free (someone@example.com)", the longest of the plan lines, at the
        // detail size (141pt): the address a row exists to show is not the first thing it loses.
        .frame(width: hasActions ? 166 : 152, alignment: .leading)
    }

    @ViewBuilder
    private var mark: some View {
        switch row.mark {
        case let .brand(stem):
            PageProviderMark(provider: stem, size: PageRowMetrics.mark)
        case .card:
            PageGlyph(symbol: "creditcard", size: 14, weight: .medium)
                .foregroundStyle(PageStyle.ink(theme))
                .frame(width: 16, height: 16)
        }
    }

    /// The eye and the grip, inside the name's column so arranging adds nothing to the left of
    /// the mark and no limit shifts sideways the moment the mode opens.
    private var actions: some View {
        HStack(spacing: 4) {
            Button {
                model.toggleHidden(row.id)
            } label: {
                PageGlyph(
                    symbol: model.hidden.contains(row.id) ? "eye.slash" : "eye",
                    size: 12,
                    weight: .semibold
                )
                .foregroundStyle(PageStyle.ink(theme).opacity(0.6))
                .frame(width: 16, height: 16)
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)
            .help(model.hidden.contains(row.id) ? "Show \(row.name)" : "Hide \(row.name)")

            VStack(spacing: 1) {
                ForEach(0..<3, id: \.self) { _ in
                    HStack(spacing: 2) {
                        Circle().fill(PageStyle.ink(theme).opacity(0.45)).frame(width: 1.6, height: 1.6)
                        Circle().fill(PageStyle.ink(theme).opacity(0.45)).frame(width: 1.6, height: 1.6)
                    }
                }
            }
            .frame(width: 12, height: 16)
            // A 12×16 handle is the right size to look at and the wrong size to hit, so the
            // touch area is grown and the dots stay where they are.
            .padding(6)
            .contentShape(Rectangle())
            .padding(-6)
            // High priority, inside a scroll view: a plain gesture there loses the vertical
            // drag to the scroller, which is exactly why the grip did nothing before.
            // `including:` keeps the handle inert outside arranging mode.
            .highPriorityGesture(
                DragGesture(minimumDistance: 2, coordinateSpace: .named("utility"))
                    .onChanged { onGripChanged?($0) }
                    .onEnded { onGripEnded?($0) },
                including: model.arranging ? .all : .none
            )
        }
    }
}

/// A hover with a grace period, for a control and the card it opens.
///
/// The card hangs off the line it explains with a few points between them, and the pointer has
/// to leave the line to reach the card. Closing on the first `false` closed the card inside that
/// gap, so the rows it lists could never be read and its list could never be scrolled: it
/// vanished while the pointer was still on its way in. An exit is scheduled instead, and
/// arriving anywhere on the pair cancels it.
@Observable
final class HoverHold {
    /// A row and its card are two targets with one hold. They are kept apart because moving
    /// from the row onto the card can deliver the card's enter *before* the row's exit: with
    /// one counter, that later exit closed the card after the delay while the pointer was
    /// still on it, and the bar behind the card opened its own popup.
    enum Zone {
        case row
        case card
    }

    private(set) var inside = false
    private var rowInside = false
    private var cardInside = false
    private var rowToken = 0
    private var cardToken = 0

    func enter(_ zone: Zone = .row) {
        switch zone {
        case .row:
            rowToken += 1
            rowInside = true
        case .card:
            cardToken += 1
            cardInside = true
        }
        sync()
    }

    func leave(_ zone: Zone = .row, after delay: TimeInterval = 0.4) {
        switch zone {
        case .row:
            rowToken += 1
            let current = rowToken
            DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak self] in
                guard let self, self.rowToken == current else { return }
                self.rowInside = false
                self.sync()
            }
        case .card:
            cardToken += 1
            let current = cardToken
            DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak self] in
                guard let self, self.cardToken == current else { return }
                self.cardInside = false
                self.sync()
            }
        }
    }

    private func sync() {
        inside = rowInside || cardInside
    }
}

// MARK: - Windows, months and balances

private struct UtilityWindowLine: View {
    @Environment(\.passyTheme) private var theme
    var window: UtilityWindow
    var pinned: Bool
    /// The gate's answer, not this row's own hold: another card may still be closing, and its
    /// background has to stay the only target until it is gone.
    var cardOpen = false
    var preview = false
    /// The page's colours, so a model is the same colour in this bar and in the ring above it.
    var palette: [String: Color] = [:]
    var onTipOpen: (Bool) -> Void = { _ in }

    /// The row, not the bar. Six points of gauge is a target you hit by luck, and the pointer
    /// crossing a 2pt gap between the label and its bar closed the card and opened it again.
    @State private var hold = HoverHold()

    private var hovering: Bool { cardOpen }

    private var tokens: Double { window.models.reduce(0) { $0 + $1.tokens } }

    /// The window's name and its span in one string, with the brackets only when there is a
    /// span to put in them.
    private var title: String {
        window.sub.isEmpty ? window.label : "\(window.label) (\(window.sub))"
    }

    var body: some View {
        // A little air under the spend card: the first limit belongs to the list, not to the
        // instrument above it, and 4pt read as one block.
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .firstTextBaseline, spacing: 4) {
                Text(window.label)
                    .font(.system(size: 12))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                    .fixedSize()
                // No span in brackets. "(5h)" sat next to a countdown reading "4h 22m", which
                // is the same fact twice in two units: the span is how long the window is, the
                // countdown is how much of it is left, and the second is the one that changes.
                // The span still names the card the bar opens, where nothing is counting down.

                // No volume on this line. A token total sat in the column between the label
                // and the percentage, and it was the first thing squeezed: at this width it
                // truncated to "1.8…", which is a figure that tells you less than its own
                // absence. The line now carries one percentage and one countdown, and the
                // volume is beside each model in the card the bar opens.
                Spacer(minLength: 4)

                Text("\(window.used)%")
                    .font(.system(size: 10.5))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.ink(theme))
                    .frame(width: 32, alignment: .trailing)
                // A window the vendor has not started has no reset to count to. Printing "0s"
                // there said the session ended the moment it began.
                Text(window.resetIn > 0 ? UFmt.until(window.resetIn) : "")
                    .font(.system(size: 10.5))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.muted(theme))
                    // "14d 23h" is seven characters; at 42pt it wrapped its hours onto the
                    // next line and made one row taller than the rest.
                    .lineLimit(1)
                    .fixedSize(horizontal: true, vertical: false)
                    .frame(width: 54, alignment: .trailing)
            }

            UtilityGauge(
                pct: window.used,
                segments: window.models,
                pinned: pinned,
                label: title,
                palette: palette,
                hovering: hovering,
                preview: preview,
                onOpenChange: onTipOpen,
                onCardHover: { inside in
                    if inside {
                        hold.enter(.card)
                        // A re-entry inside the grace period leaves `inside` true, so the
                        // onChange below would not fire; the active row is set on every enter.
                        onTipOpen(true)
                    } else {
                        hold.leave(.card)
                    }
                }
            ) {
                UtilityTipCard(title: title, right: "\(window.used)%") {
                    // A window the vendor has spent but this machine has no record of. The
                    // figures come from the ledger, and the ledger only knows the requests
                    // that came through this gateway: a session spent in a vendor's own app,
                    // or through another gateway, leaves the percentage real and the rows
                    // absent. The card drew the title, then a blank gap, then the reset, which
                    // reads as a card that failed to load rather than as one with nothing to
                    // list. Saying so is the honest answer, and it is why the number and the
                    // rows can disagree without either being wrong.
                    if window.models.isEmpty {
                        Text(window.used > 0 ? "spent outside this gateway" : "nothing spent yet")
                            .font(.system(size: 10))
                            .foregroundStyle(PageStyle.muted(theme))
                            .lineLimit(1)
                    }
                    if !window.models.isEmpty {
                        UtilityTipList(rows: window.models.sorted { $0.weight > $1.weight }) { name in
                            palette[name] ?? UFmt.modelColour(name, window.models.map(\.name))
                        }
                    }
                    // Only when the window moved something. A "tokens 0" under a spent bar
                    // was a figure that had never been measured, not one that was zero.
                    //
                    // The total is the two columns the rows above it are: the volume, and what
                    // that volume was worth. The card listed a figure per model and never the
                    // sum, so the one number the window is judged by was the one it left out.
                    if tokens > 0 {
                        UtilityTipTotal(
                            label: "tokens",
                            value: UFmt.compact(tokens),
                            price: price(of: window.models)
                        )
                    }
                } footer: {
                    Text("resets in \(UFmt.until(window.resetIn))")
                }
            }
        }
        // The row is the target, not the 6pt bar inside it: the title, the figures and the
        // bar itself, with no gap to fall through between them.
        .contentShape(Rectangle())
        .onHover { inside in
            if inside {
                hold.enter(.row)
                onTipOpen(true)
            } else {
                hold.leave(.row)
            }
        }
        // The lift follows the held state, not the raw pointer: a card that has been entered
        // must not drop behind the rows it crosses while it is being read.
        .onChange(of: hold.inside) { _, open in
            onTipOpen(open)
        }
    }
}

private struct UtilityMonthLine: View {
    @Environment(\.passyTheme) private var theme
    var month: UtilityMonth
    var rowID: String
    var model: UtilityModel

    @State private var hold = HoverHold()

    /// The month has no limit behind it, so there is no bar to hang a card off and no
    /// percentage to read: it is a line of figures, and the card is the line's own. That is
    /// also what made opening a row whose only allowance is weekly look like opening nothing.
    private var key: String { "\(rowID):month" }
    private var open: Bool { model.shownTip == key }
    private var empty: Bool { month.models.isEmpty && month.spent <= 0 }

    var body: some View {
        VStack(alignment: .leading, spacing: 8) {
        HStack(alignment: .firstTextBaseline, spacing: 4) {
            // "Month" needs no "(30d)": the countdown on the same line already says how much of
            // the period is left, and a bracket that restates the period beside the number of
            // days remaining is the same fact twice in two units.
            Text("Month")
                .font(.system(size: 12))
                .foregroundStyle(PageStyle.ink(theme))

            // No token total on this line. It shared the row with the figure and the countdown,
            // and three figures in the width of two pushed "23d 10h" onto a second line, which
            // made the month taller than every window above it. The volume is in the card the
            // line opens, beside each model's own figure, where there is room to read it.
            Spacer(minLength: 4)

            // A percentage only when there is a cap behind it. The month has none: it is what
            // the plan served, not a share of an allowance the vendor never states. A month
            // with nothing in it says so rather than printing "$0.00", which beside a period
            // reads as a figure that failed to load instead of as a period nobody used.
            if month.used >= 0 {
                Text("\(month.used)%")
                    .font(.system(size: 10.5))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.ink(theme))
                    .frame(width: 44, alignment: .trailing)
            } else if empty {
                // A month nobody spent against is zero, not a missing figure: "no spend" in
                // the slot every window above it fills with a percentage was a different kind
                // of fact in the same column. The card still explains the empty period.
                Text("0%")
                    .font(.system(size: 10.5))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.ink(theme))
                    .frame(width: 44, alignment: .trailing)
            } else {
                Text(UsageFormat.usd2(month.spent))
                    .font(.system(size: 10.5))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.muted(theme))
                    .frame(width: 44, alignment: .trailing)
            }
            // The same slot the window lines give their countdown: 54pt, one line, no wrapping.
            // At 42 a two-unit span ("23d 10h") broke across two lines.
            Text(UFmt.until(UtilityModel.monthReset))
                .font(.system(size: 10.5))
                .monospacedDigit()
                .foregroundStyle(PageStyle.muted(theme))
                .lineLimit(1)
                .fixedSize(horizontal: true, vertical: false)
                .frame(width: 54, alignment: .trailing)

        }

        // The month has no allowance to divide by, so its bar is composition and not a share:
        // the fill says what the period was spent on, and there is no percentage printed beside
        // it because there is nothing for one to be a percentage of. Without it the month was a
        // line of figures where every window above it was a bar, which reads as a limit that
        // failed to draw.
        UtilityBar(
            pct: month.models.isEmpty ? 0 : 100,
            segments: month.models,
            palette: model.palette,
            split: true
        )
        }
        .contentShape(Rectangle())
        .onHover { inside in
            if inside {
                hold.enter(.row)
                model.requestPopup(key, true)
            } else {
                hold.leave(.row)
            }
        }
        .onChange(of: hold.inside) { _, inside in
            model.requestPopup(key, inside)
        }
        .overlay(alignment: .topLeading) {
            UtilityCardChrome(open: open) { card }
                .onHover { inside in
                    if inside {
                        hold.enter(.card)
                        model.requestPopup(key, true)
                    } else {
                        hold.leave(.card)
                    }
                }
        }
        .zIndex(open ? 5 : 0)
    }

    /// What the month was spent on, in dollars: the ledger's own thirty days for this
    /// connection, summed from the same rows it lists so the two cannot disagree.
    private var card: some View {
        UtilityTipCard(title: "Month (30d)", right: month.used >= 0 ? "\(month.used)%" : money) {
            if empty {
                Text("nothing spent in thirty days")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .lineLimit(1)
            } else if month.models.isEmpty {
                // The same blank as a window card: a month spent elsewhere has a figure and no
                // models to list it by.
                Text("spent outside this gateway")
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .lineLimit(1)
            }
            if !month.models.isEmpty {
                UtilityTipList(rows: month.models.sorted { $0.weight > $1.weight }) { name in
                    model.colour(of: name)
                }
            }
            // The total, when there is a volume to total. It printed "tokens 0" under a bar
            // that was not empty on a connection whose ledger has spans but no token counts,
            // which is why it went; the guard is what keeps it honest, and the money beside it
            // is the sum of the lines above.
            let volume = month.models.reduce(0) { $0 + $1.tokens }
            if volume > 0 {
                UtilityTipTotal(
                    label: "tokens",
                    value: UFmt.compact(volume),
                    price: price(of: month.models)
                )
            }
        } footer: {
            Text("resets in \(UFmt.until(UtilityModel.monthReset))")
        }
    }

    private var money: String {
        price(of: month.models) ?? (month.spent > 0 ? UsageFormat.usd2(month.spent) : "")
    }
}

/// The balance line: a cap you set in dollars, the volume behind it, and the period it rolls
/// over in.
///
/// The editor is the row's own line, not a dialog: click the line and the fields appear
/// underneath — Amount and three interval chips. Typing moves the bar live and writes 500ms
/// after the last key; blur, Enter, Escape and an interval click write immediately, and a
/// pending write survives the row closing under it.
private struct UtilityBalanceLine: View {
    @Environment(\.passyTheme) private var theme
    var row: UtilityRow
    var cap: UtilityCap
    var model: UtilityModel
    var preview = false
    var editorOpen = false

    @State private var open: Bool
    /// The card is part of the target: it hangs below the bar, so the pointer leaves the
    /// row's own bounds to reach it. A plain `onHover` closed the card in that gap.
    @State private var hold = HoverHold()
    @State private var draft: String
    @State private var period: BudgetInterval
    @State private var pending: Task<Void, Never>?
    @State private var stored: (amount: String, every: BudgetInterval)?

    init(row: UtilityRow, cap: UtilityCap, model: UtilityModel, preview: Bool = false, editorOpen: Bool = false) {
        self.row = row
        self.cap = cap
        self.model = model
        self.preview = preview
        self.editorOpen = editorOpen
        // The editor opens on what is stored, not on an empty field: a cap you set has to
        // read back the moment the line opens.
        _open = State(initialValue: editorOpen)
        _draft = State(initialValue: cap.limit.map { UFmt.limitField($0) } ?? "")
        _period = State(initialValue: cap.interval)
    }

    private var tokens: Double { row.models.reduce(0) { $0 + $1.tokens } }
    private var liveLimit: Double? { open ? UFmt.toLimit(draft) : cap.limit }
    private var capped: Bool { (liveLimit ?? 0) > 0 }
    private var pct: Int {
        guard let limit = liveLimit, limit > 0 else { return 0 }
        return min(100, Int((row.spent / limit * 100).rounded()))
    }
    private var label: String { capped ? "Balance" : "Usage" }
    private var key: String { "\(row.id):balance" }
    private var hovering: Bool { model.hoveredTip == key }

    /// A subscription row with no window and no cap is a plan this app could not read: the
    /// vendor was not signed in on this machine, or it refused. Drawing "0%" there said the
    /// plan had spent nothing, which is a claim about the user's money made from no data.
    /// A percentage exists only where a cap does. Without one, the row has volume and no
    /// allowance, so "0%" was the share of a limit nobody set: it read as "nothing spent" and
    /// meant "nothing to compare against".
    private var unreported: Bool { !capped }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            Button { toggle() } label: {
                VStack(alignment: .leading, spacing: 6) {
                    HStack(alignment: .firstTextBaseline, spacing: 6) {
                        // An unmetered target is not a balance of nothing: it is usage you
                        // are tracking, in the period you set, with a reset still applying.
                        // One word, one line: the figures to the right are the flexible
                        // half of this row, and a label that hyphenates is not a label.
                        Text(label)
                            .font(.system(size: 12))
                            .foregroundStyle(PageStyle.ink(theme))
                            .lineLimit(1)
                            .fixedSize()
                        // No "(30d)" here for the same reason as the windows: the countdown
                        // on this line already says how much of the period is left, and the
                        // period itself names the card the bar opens.

                        group

                        // No volume here either. It was the only figure on an uncapped row,
                        // which is why it was added, and the money on that row now says the
                        // same thing in the unit the row is judged in. The tokens are in the
                        // card, on the model's own line.
                        Spacer(minLength: 4)

                        if unreported {
                            // Nothing in the slot. "Not reported" beside "No cap" was two
                            // apologies for one absence, and the row already says Usage with
                            // no percentage because there is nothing to divide by.
                            EmptyView()
                        } else {
                            Text("\(pct)%")
                                .font(.system(size: 10.5))
                                .monospacedDigit()
                                .foregroundStyle(PageStyle.ink(theme))
                                .frame(width: 38, alignment: .trailing)
                        }
                        if unreported {
                            // A month has a boundary even when nobody set a cap: the period
                            // rolls over on the first, and that is a fact about the calendar
                            // rather than a claim about a limit. Other uncapped rows still have
                            // no boundary to count to and keep the words.
                            if cap.interval == .month {
                                CountdownText(minutes: cap.interval.resetIn, builtAt: cap.builtAt)
                            } else {
                                Text("No cap")
                                .font(.system(size: 10.5))
                                .foregroundStyle(PageStyle.muted(theme))
                                .frame(width: 54, alignment: .trailing)
                            }
                        } else {
                            CountdownText(minutes: cap.interval.resetIn, builtAt: cap.builtAt)
                        }
                    }

                    // An uncapped connection still has a shape: what the period was spent on.
                    // The bar is drawn as composition, not as a share of a limit, and no
                    // percentage is printed beside it because there is nothing to divide by.
                    UtilityGauge(
                        // With nothing recorded there is no shape to draw: a full bar in the
                        // warning colour said "at the limit" about a row that has no limit and
                        // no traffic.
                        pct: capped ? pct : (row.models.isEmpty ? 0 : 100),
                        // Composition, not a share of a limit. Passing no segments on an
                        // uncapped row left the bar one threshold colour — a full red stripe
                        // on a Passy window whose ring above it was three model colours.
                        segments: row.models,
                        pinned: open,
                        label: label,
                        palette: model.palette,
                        hovering: hovering,
                        preview: preview,
                        composition: !capped,
                        onOpenChange: { inside in
                            model.requestPopup(key, inside)
                        },
                        // The card is part of the target, so the pointer can rest on its list.
                        onCardHover: { inside in
                            if inside {
                                hold.enter(.card)
                                model.requestPopup(key, true)
                            } else {
                                hold.leave(.card)
                            }
                        }
                    ) {
                        UtilityTipCard(
                            title: label,
                            right: capped
                                ? "\(UsageFormat.usd2(row.spent)) / \(UFmt.limit(liveLimit ?? 0))"
                                : UsageFormat.usd2(row.spent)
                        ) {
                            // Same blank as the window card, for the same reason.
                            if row.models.isEmpty {
                                Text("spent outside this gateway")
                                    .font(.system(size: 10))
                                    .foregroundStyle(PageStyle.muted(theme))
                                    .lineLimit(1)
                            }
                            if !row.models.isEmpty {
                                UtilityTipList(rows: row.models.sorted { $0.weight > $1.weight }) { name in
                                    model.colour(of: name)
                                }
                            }
                            if tokens > 0 {
                                UtilityTipTotal(
                                    label: "tokens",
                                    value: UFmt.compact(tokens),
                                    price: price(of: row.models)
                                )
                            }
                        } footer: {
                            Text("resets in \(UFmt.until(cap.interval.resetIn))")
                        }
                    }
                }
                .contentShape(Rectangle())
            }
            .buttonStyle(.plain)

            if open { editor }
        }
        .contentShape(Rectangle())
        // The row is the target, as on the other two: the label and the bar share one hover,
        // so crossing from one to the other does not close the card and open it again.
        .onHover { inside in
            if inside {
                hold.enter(.row)
                model.requestPopup(key, true)
            } else {
                hold.leave(.row)
            }
        }
        .onChange(of: hold.inside) { _, inside in
            model.requestPopup(key, inside)
        }
        // The timer is not the authority on what was typed: a row that closes, scrolls away
        // or swaps tabs still lands the last figure. Straight to the store, because a view on
        // its way out has nothing left to confirm anything to.
        .onDisappear { flush() }
    }

    @ViewBuilder
    private var group: some View {
        // A capped row prints no volume: the percentage beside it is the figure the cap is
        // about, and a token total in the column between the label and it was the one thing
        // that got truncated at this width.
        if !capped {
            // No cap, but the period is still real. The money takes the muted column the
            // tokens used to sit in, not the ink one the percent sits in: a dollar figure
            // printed where every other row prints a percentage reads as a percentage.
            Text(row.spent > 0 ? UsageFormat.usd2(row.spent) : "")
                .font(.system(size: 10))
                .monospacedDigit()
                .foregroundStyle(PageStyle.muted(theme))
                .lineLimit(1)
                .frame(maxWidth: .infinity, alignment: .trailing)
        }
    }

    private var editor: some View {
        VStack(alignment: .leading, spacing: 8) {
            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 1)

            HStack(alignment: .top, spacing: 8) {
                VStack(alignment: .leading, spacing: 4) {
                    Text("Amount")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                    HStack(spacing: 4) {
                        Text("$")
                            .font(.system(size: 11))
                            .foregroundStyle(PageStyle.muted(theme))
                        TextField("50", text: $draft)
                            .textFieldStyle(.plain)
                            .font(.system(size: 12))
                            .foregroundStyle(PageStyle.ink(theme))
                            .onChange(of: draft) { _, value in
                                // Whole dollars, which is how a limit is set: a cap of
                                // `40.50` beside a `$40` label reads as the same cap, and a
                                // round number is what someone actually means. A pasted
                                // "1,200.50" keeps its dollars and drops the rest.
                                var digits = ""
                                for character in value {
                                    if character == "." || character == "," { break }
                                    if character.isNumber { digits.append(character) }
                                }
                                if digits != value { draft = digits }
                                typed()
                            }
                            .onSubmit { flush() }
                            .onExitCommand { flush(); open = false }
                    }
                    .padding(.horizontal, 8)
                    .frame(height: 28)
                    .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 8, style: .continuous))
                }

                VStack(alignment: .leading, spacing: 4) {
                    Text("Interval")
                        .font(.system(size: 10))
                        .foregroundStyle(PageStyle.muted(theme))
                    // Three options, so chips rather than a menu: a select would hide two
                    // thirds of the answer behind a click.
                    HStack(spacing: 4) {
                        ForEach(BudgetInterval.allCases) { interval in
                            let on = interval == period
                            Button {
                                pending?.cancel()
                                pending = nil
                                stored = nil
                                period = interval
                                commit()
                            } label: {
                                Text(interval.rawValue)
                                    .font(.system(size: 11, weight: on ? .semibold : .regular))
                                    .foregroundStyle(on ? PageStyle.ink(theme) : PageStyle.muted(theme))
                                    .frame(height: 24)
                                    .padding(.horizontal, 8)
                                    .background(
                                        on ? PageStyle.ink(theme).opacity(0.09) : .clear,
                                        in: RoundedRectangle(cornerRadius: 7, style: .continuous)
                                    )
                                    .contentShape(Rectangle())
                            }
                            .buttonStyle(.plain)
                        }
                    }
                    .frame(height: 28)
                }
                .fixedSize()
            }
        }
        .padding(.top, 6)
    }

    // MARK: Commit points

    private func toggle() {
        if open {
            // Closing is not a reason to drop what was typed.
            flush()
            open = false
            return
        }
        // Reopening starts from what is stored, not from a draft that already saved.
        draft = cap.limit.map { UFmt.limitField($0) } ?? ""
        period = cap.interval
        open = true
    }

    private func typed() {
        stored = (draft, period)
        pending?.cancel()
        pending = Task {
            try? await Task.sleep(for: .milliseconds(500))
            guard !Task.isCancelled else { return }
            pending = nil
            stored = nil
            commit()
        }
    }

    private func flush() {
        if stored != nil || pending != nil {
            pending?.cancel()
            pending = nil
            stored = nil
            commit()
        }
    }

    private func commit() {
        model.setCap(row.id, UtilityCap(limit: UFmt.toLimit(draft), interval: period))
    }
}

// MARK: - The gauge

/// One gauged figure with the models inside it.
///
/// A window, the month and a balance are three different measures, but they are all "a cap, a
/// fill, and who spent it", so they draw the same control: one tone from the meter ramp at
/// rest, **the models in their own colours on hover**, with a card naming each one. `pinned`
/// keeps the colours while a row is expanded, so the answer to "who spent this" does not
/// disappear when the pointer leaves the bar that was just opened.
private struct UtilityGauge<Tip: View>: View {
    @Environment(\.passyTheme) private var theme
    var pct: Int
    var segments: [UtilityFigure]
    var pinned: Bool
    var label: String
    /// The pointer is anywhere in the row this gauge belongs to, not just on its 6pt bar.
    var hovering: Bool
    var preview: Bool
    /// This bar has no limit behind it, so there is nothing to read against the ramp: it is a
    /// composition of what the period was spent on, at rest as well as under the pointer.
    var composition = false
    var palette: [String: Color] = [:]
    var tip: () -> Tip
    /// Told whenever the card opens or closes, so the page can lift this row above the rows
    /// the card crosses.
    var onOpenChange: (Bool) -> Void
    /// Told when the pointer enters or leaves the card itself. The card is part of the target:
    /// reaching it means leaving the bar, and a card that closed on the way in could not be
    /// read, let alone scrolled.
    var onCardHover: (Bool) -> Void

    init(
        pct: Int,
        segments: [UtilityFigure],
        pinned: Bool,
        label: String,
        palette: [String: Color] = [:],
        hovering: Bool = false,
        preview: Bool = false,
        composition: Bool = false,
        onOpenChange: @escaping (Bool) -> Void = { _ in },
        onCardHover: @escaping (Bool) -> Void = { _ in },
        @ViewBuilder tip: @escaping () -> Tip
    ) {
        self.pct = pct
        self.segments = segments
        self.pinned = pinned
        self.label = label
        self.palette = palette
        self.hovering = hovering
        self.preview = preview
        self.composition = composition
        self.onOpenChange = onOpenChange
        self.onCardHover = onCardHover
        self.tip = tip
    }

    private var open: Bool { hovering || preview }
    /// Split into the models' own colours when the bar is being read closely: under the
    /// pointer, opened from a capture, or pinned by an expanded row. At rest the bar carries
    /// one colour from the threshold ramp (`meterTone`), so the row says *how far along* it is
    /// before it says *who* spent it.
    ///
    /// This is the reference's own rule. Splitting at rest drew every window as a small
    /// three-colour bar, which reads as a legend for a card that is not open, and it took the
    /// ramp away from the one place it is most useful: a 71% window at a glance is orange, and
    /// nothing else on the page has to be hovered to find that out.
    ///
    /// A row with no limit is the exception to the ramp: there is no "how far along" to say,
    /// so the bar says who spent it from the start. Drawn in one threshold colour it looked
    /// like a bar at its limit, which is the one thing an uncapped row is not.
    private var split: Bool { !segments.isEmpty && (open || pinned || composition) }

    var body: some View {
        UtilityBar(pct: pct, segments: segments, palette: palette, split: split)
            .overlay(alignment: .topLeading) {
                UtilityCardChrome(open: open, card: tip)
                    .onHover(perform: onCardHover)
            }
            .zIndex(hovering ? 5 : 0)
    }
}

/// A bar: the track, and a fill made of the models that spent it.
///
/// Split out of the gauge because the month line needs exactly this and no card of its own —
/// the card belongs to the line there, not to a six point bar. A month nobody spent is a track
/// with no fill, which is the same rule the windows follow: the track is the period, and the
/// fill is what came of it.
private struct UtilityBar: View {
    @Environment(\.passyTheme) private var theme
    var pct: Int
    var segments: [UtilityFigure]
    /// The page's colours. Empty falls back to the row's own models, which is what a bar with
    /// no model beside it should do rather than inventing a palette.
    var palette: [String: Color] = [:]
    /// The models' own colours rather than the threshold ramp: there is no "how far along" to
    /// say, so the fill says who spent it.
    var split: Bool

    var body: some View {
        GeometryReader { proxy in
            ZStack(alignment: .leading) {
                // A zero fill is a real state, not an absent one: the track stays drawn at full
                // width, so a limit nobody has spent against reads as "0% of something".
                Capsule().fill(PageStyle.track(theme))

                HStack(spacing: 0) {
                    ForEach(segmentsOfBar) { segment in
                        Rectangle()
                            .fill(segment.colour)
                            .frame(width: proxy.size.width * fillFraction * segment.share)
                    }
                }
                .frame(width: proxy.size.width * fillFraction, alignment: .leading)
                .clipShape(Capsule())
            }
        }
        .frame(height: 6)
    }

    private var fillFraction: CGFloat {
        min(1, max(0, CGFloat(pct) / 100))
    }

    private struct Segment: Identifiable {
        var id: String { name }
        var name: String
        var colour: Color
        var share: CGFloat
    }

    /// Segment widths are scaled to each other inside the fill, not to the window: every model
    /// reports against its own sub-limit, so the widths say which model eats the window while
    /// the card keeps each model's own percentage honest beside it.
    private var segmentsOfBar: [Segment] {
        let total = segments.reduce(0) { $0 + $1.weight }
        guard split, total > 0 else {
            return [Segment(name: "rest", colour: UFmt.meterTone(pct, theme), share: 1)]
        }
        let names = segments.map(\.name)
        return segments.map {
            Segment(
                name: $0.name,
                colour: palette[$0.name] ?? UFmt.modelColour($0.name, names),
                share: CGFloat($0.weight / total)
            )
        }
    }
}

// MARK: - The hover card

private struct UtilityTipCard<Content: View, Footer: View>: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var right: String
    var content: () -> Content
    var footer: () -> Footer

    init(
        title: String,
        right: String,
        @ViewBuilder content: @escaping () -> Content,
        @ViewBuilder footer: @escaping () -> Footer
    ) {
        self.title = title
        self.right = right
        self.content = content
        self.footer = footer
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                Text(title)
                    .font(.system(size: 11))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                Spacer(minLength: 0)
                Text(right)
                    .font(.system(size: 10))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.muted(theme))
            }

            VStack(alignment: .leading, spacing: 4) {
                content()
            }
            .padding(.top, 6)

            // No rule above the footer. The card already reads as one block, and the line
            // drew a border between a window's models and its own total as though the total
            // were a separate subject.
            footer()
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
                .padding(.top, 9)
                .frame(maxWidth: .infinity, alignment: .leading)
        }
    }
}

/// The card that hangs off a control: the page's size, paper, shadow and position.
///
/// It lives here because four controls open one and each had grown its own copy of these
/// twenty lines. It hangs below whatever it explains, at the width the page uses.
/// Drawn whether or not it is open, because a conditional overlay's alignment guide comes from
/// the empty branch, which centred the card on the control instead of hanging it below.
private struct UtilityCardChrome<Card: View>: View {
    @Environment(\.passyTheme) private var theme
    var open: Bool
    @ViewBuilder var card: () -> Card

    var body: some View {
        card()
            .padding(.horizontal, 10)
            .padding(.vertical, 8)
            // 196 is the width this card has always had, and it is the page's: the card hangs
            // off a control near the right edge, so a wider one is clipped by the panel rather
            // than simply overflowing. A figure too long for this width is the problem to fix,
            // not the card.
            .frame(width: 196, alignment: .leading)
            // The shadow belongs to the card's own shape, not to the card: a shadow on the
            // whole view makes AppKit give the overlay its own layer, and that layer lands
            // *under* the rows it is describing — the tooltip then has every row on the page
            // printed through it.
            .background(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .fill(PageStyle.solidCard(theme))
                    .shadow(color: .black.opacity(0.28), radius: 15, x: 0, y: 10)
            )
            .overlay(
                RoundedRectangle(cornerRadius: 10, style: .continuous)
                    .strokeBorder(PageStyle.rule(theme), lineWidth: 1)
            )
            .offset(x: 8)
            .alignmentGuide(.top) { $0[.top] - 6 }
            .opacity(open ? 1 : 0)
            // The card is part of its target, not a picture of it: the pointer has to be able
            // to rest on it and the wheel has to reach the list inside it. Closed it stays out
            // of the way of whatever bar sits under it. The whole rectangle counts, corners
            // included, so the bar behind a rounded corner cannot open its own card.
            .contentShape(Rectangle())
            .allowsHitTesting(open)
    }
}

/// The models a bar was spent on: five rows tall, scrollable past that.
///
/// The card hangs off the bar while the page's own list scrolls behind it. Without a list
/// of its own the wheel went to the page, which moved a different bar under the pointer and
/// opened that bar's card instead: the one thing the pointer was over was the one thing it
/// could not scroll. The same five-row list the Usage bucket card uses.
private struct UtilityTipList: View {
    @Environment(\.passyTheme) private var theme
    var rows: [UtilityFigure]
    /// The colour a model is drawn with on this page, from the page's own palette.
    var colour: (String) -> Color

    /// One row: the swatch, a 10pt line, and the 3pt gap under it. Measured pitch, so five
    /// rows land on the frame's edge instead of showing a sliver of the sixth.
    private let rowHeight: CGFloat = 16.3
    private let visibleRows = 5

    var body: some View {
        let height = min(CGFloat(rows.count), CGFloat(visibleRows)) * rowHeight
        let more = rows.count > visibleRows
        VStack(alignment: .leading, spacing: 2) {
            ScrollView(.vertical) {
                VStack(alignment: .leading, spacing: 3) {
                    ForEach(rows) { figure in
                        UtilityTipRow(
                            colour: colour(figure.name),
                            name: figure.name,
                            volume: UFmt.compact(figure.tokens),
                            // Money, as on every other row: the figure beside a model is what
                            // its tokens were worth. The bar's own percentage is printed once,
                            // at the top of the card.
                            //
                            // A row under a cent is shown as the fraction it is, at the two
                            // significant figures a share can claim rather than the six a
                            // float happens to have.
                            value: UFmt.usdShare(figure.weight)
                        )
                    }
                }
                .padding(.trailing, 2)
            }
            .frame(height: height)
            // Shown only when there is something below the fold: a permanent scrollbar beside
            // five rows claimed the list was longer than it is.
            .scrollIndicators(more ? .visible : .never)
            // The count says how many there are beyond the five that fit, without hiding one.
            if more {
                Text("\(rows.count) models, scroll for more")
                    .font(.system(size: 9))
                    .foregroundStyle(PageStyle.muted(theme))
            }
        }
    }
}

private struct UtilityTipRow: View {
    @Environment(\.passyTheme) private var theme
    var colour: Color
    var name: String
    var volume: String?
    var value: String

    var body: some View {
        HStack(spacing: 6) {
            RoundedRectangle(cornerRadius: 2, style: .continuous)
                .fill(colour)
                .frame(width: 6, height: 6)
            Text(name)
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.ink(theme))
                .lineLimit(1)
            Spacer(minLength: 4)
            if let volume {
                Text(volume)
                    .font(.system(size: 10))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.muted(theme))
            }
            Text(value)
                .font(.system(size: 10))
                .monospacedDigit()
                .foregroundStyle(PageStyle.muted(theme))
        }
    }
}

private struct UtilityTipTotal: View {
    @Environment(\.passyTheme) private var theme
    var label: String
    /// The volume, in the same column as the model rows' volumes.
    var value: String
    /// What those tokens were worth, in the same column as the model rows' money. The card
    /// listed a figure per model and then a token count, so the sum of the money it printed
    /// was the one number it did not print: a person adding four sub-cent rows to find out
    /// what the window cost.
    var price: String?

    var body: some View {
        HStack(spacing: 6) {
            Text(label)
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
            Spacer(minLength: 4)
            Text(value)
                .font(.system(size: 10))
                .monospacedDigit()
                .foregroundStyle(PageStyle.ink(theme))
            if let price {
                Text(price)
                    .font(.system(size: 10))
                    .monospacedDigit()
                    .foregroundStyle(PageStyle.ink(theme))
            }
        }
        .padding(.top, 4)
        .overlay(alignment: .top) {
            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 1)
                .offset(y: -2)
        }
    }
}

// MARK: - Which way the ring is cut

enum UtilityCut: String, CaseIterable, Identifiable {
    case model = "Model"
    case card = "Card"
    case provider = "Provider"

    var id: String { rawValue }
}

// MARK: - Data

struct UtilityFigure: Identifiable, Hashable {
    /// The model (or card or provider) name, which is also how a colour is keyed.
    var name: String
    /// A window counts the model's own percentage; the month counts dollars.
    var weight: Double
    var tokens: Double
    var id: String { name }
}

struct UtilityWindow: Identifiable {
    var id: String
    var label: String
    /// The technical span, kept small: `5h`, `7d`.
    var sub: String
    /// How long the window is, in minutes, and zero when the vendor did not say. It is what
    /// tells a row that already draws a month apart from one that does not: a monthly allowance
    /// and the ledger's own thirty days are the same period twice on one row.
    var span: Double = 0
    var used: Int
    /// Minutes, never a string: one formatter writes every reset, so no row can say "Mon"
    /// while the one above it says "2h 14m".
    var resetIn: Double
    var models: [UtilityFigure]
}

/// A countdown that walks. A reset stamp is fixed, but the number beside it is not: it used
/// to be computed once when the rows were built, so "15m 23s" sat still until the next reload
/// and looked like a stopped clock. TimelineView re-renders this label on its own.
private struct CountdownText: View {
    @Environment(\.passyTheme) private var theme
    var minutes: Double
    var builtAt: Date
    var width: CGFloat = 54

    var body: some View {
        TimelineView(.periodic(from: .now, by: 15)) { context in
            let spent = context.date.timeIntervalSince(builtAt) / 60
            Text(UFmt.until(max(0, minutes - spent)))
                .font(.system(size: 10.5))
                .monospacedDigit()
                .foregroundStyle(PageStyle.muted(theme))
                // One line, always: "14d 23h" at 46pt wrapped its hours onto a second line and
                // left the row taller than its neighbours for a figure that is one token.
                .lineLimit(1)
                .fixedSize(horizontal: true, vertical: false)
                .frame(width: width, alignment: .trailing)
        }
    }
}

struct UtilityMonth {
    /// The invoice, as the tooltip's right-hand figure.
    var spent: Double
    var used: Int
    var tokens: Double
    var models: [UtilityFigure]
}

enum BudgetInterval: String, CaseIterable, Identifiable {
    case day = "Day"
    case week = "Week"
    case month = "Month"

    var id: String { rawValue }

    var resetIn: Double {
        switch self {
        case .day: 1_440
        case .week: BudgetInterval.weekReset
        case .month: UtilityModel.monthReset
        }
    }

    /// Minutes until the week rolls over. The calendar's own next week start, because "twenty
    /// two minus seventeen plus one" was arithmetic on the day the mock was drawn, not a
    /// boundary anyone could check.
    private static var weekReset: Double {
        let calendar = Calendar.current
        let now = Date()
        guard let next = calendar.date(
            from: calendar.dateComponents([.yearForWeekOfYear, .weekOfYear], from: now)
        ).flatMap({ calendar.date(byAdding: .weekOfYear, value: 1, to: $0) }) else { return 0 }
        return max(0, next.timeIntervalSince(now) / 60)
    }
}

/// The two fields are one cap, so they are always written together.
struct UtilityCap: Equatable {
    var limit: Double?
    var interval: BudgetInterval
    /// When the row was built. The countdown needs an origin, because a number of minutes
    /// with nothing behind it cannot tick down.
    var builtAt = Date()
}

enum UtilityMark {
    case brand(String)
    case card
}

struct UtilityRow: Identifiable {
    var id: String
    var name: String
    /// The one line under the name: what you pay for *and* who pays for it, or a usage key's
    /// name, which is the only identity it has.
    var plan: String
    var mark: UtilityMark
    var windows: [UtilityWindow]
    var month: UtilityMonth?
    /// A cap you can set. Subscriptions have one per window instead, so theirs is nil until
    /// the backend stores a monthly cap.
    var cap: UtilityCap?
    /// What the balance has spent, in dollars.
    var spent: Double
    var models: [UtilityFigure]
    var pending = false
    /// The vendor's own sentence when its plan could not be read, and nil when it answered or
    /// when this connection has no plan at all. A row with an error prints it where the gauge
    /// would be: a plan nobody could read has no percentage, and drawing one would be a claim
    /// about the user's money made from no data.
    var error: String?
    /// What this connection's tokens would have cost at published pay-per-token rates. An
    /// equivalent, never a payment: a flat fee has no per-token price, so this is the only
    /// figure that says whether the subscription is worth what it costs.
    var valueUSD: Double?
    /// Tokens behind `valueUSD` that carry no published price, so the figure is a floor. Shown
    /// in the tooltip only, because a row is a glance and a caveat is not.
    var unpricedTokens: Int?
}

struct UtilityContribution: Identifiable {
    var id: String
    var model: String
    /// The account's label, which is the provider cut's slice name.
    var provider: String
    var providerMark: String
    var card: String
    var tokens: Double
    var usd: Double
}

struct UtilitySlice: Identifiable {
    var id: String
    var label: String
    var colour: Color
    var tokens: Double
    var usd: Double
    var share: Int
    var start: CGFloat
    var end: CGFloat
}

@Observable
final class UtilityModel {
    /// What is left of the month. The mock calendar is November 2026 with today the 17th, so a
    /// monthly cap rolls over with the calendar — the same units every window's reset uses.
    /// Minutes until the month rolls over, which is midnight on the first, not thirty days from
    /// whenever this app was opened. A person who starts on the fifteenth has a month that ends
    /// with the calendar, and a countdown that slid forward every launch was measuring nothing.
    static var monthReset: Double {
        let calendar = Calendar.current
        let now = Date()
        guard let firstOfNext = calendar.date(
            from: calendar.dateComponents([.year, .month], from: now)
        ).flatMap({ calendar.date(byAdding: .month, value: 1, to: $0) }) else { return 0 }
        return max(0, firstOfNext.timeIntervalSince(now) / 60)
    }

    var cut: UtilityCut = .model
    /// What the person typed into the page's search field.
    var query = ""
    var cardSel: Set<String> = []
    var providerSel: Set<String> = []
    var modelSel: Set<String> = []

    /// Whether any chip is narrowing the page. Two different empty pages wear the same
    /// instrument, and the sentence under it has to know which one it is on.
    var isFiltered: Bool {
        !searchTerm.isEmpty || !cardSel.isEmpty || !providerSel.isEmpty || !modelSel.isEmpty
    }

    /// The slice a pointer is on, from either drawing: the arc or its row in the list.
    var hoveredSlice: String?

    /// Every hover card on this page goes through one gate: while one is up, another cannot
    /// open, whatever bar sits behind it. A card that is closing still counts as up.
    @ObservationIgnored private let popupGate = PopupGate()

    /// The gauge whose card is open, as `row:window`, `row:month` or `row:balance`.
    ///
    /// A card hangs off its bar and crosses the line below it, so the row that owns it has to
    /// be drawn after its neighbours: without that the next row's heading and bar are printed
    /// straight through the card, which is what "the tip goes under" looked like.
    var hoveredTip: String?

    /// The card that is drawn right now: the pointer's, or a capture's stand-in. Both have to
    /// lift the same way, or a screenshot of an open card is a screenshot of the bug.
    var shownTip: String? { hoveredTip ?? previewTip }

    func requestPopup(_ id: String, _ inside: Bool) {
        popupGate.request(id, inside)
        applyPopup()
    }

    /// The ring's two drawings are separate sources: moving from a legend row onto its arc
    /// hands the card over without either source's exit closing the other's request.
    func requestSliceArc(_ id: String, _ inside: Bool) {
        requestPopup("ringArc:\(id)", inside)
    }

    func requestSliceLegend(_ id: String, _ inside: Bool) {
        requestPopup("ringLegend:\(id)", inside)
    }

    /// Closes whatever is up, for a filter change that replaces the rows the card was describing.
    func dismissPopup() {
        popupGate.dismiss()
        applyPopup()
    }

    private func applyPopup() {
        let active = popupGate.active
        if let active {
            if active.hasPrefix("ringArc:") {
                hoveredSlice = String(active.dropFirst("ringArc:".count))
                hoveredTip = nil
                return
            }
            if active.hasPrefix("ringLegend:") {
                hoveredSlice = String(active.dropFirst("ringLegend:".count))
                hoveredTip = nil
                return
            }
        }
        hoveredSlice = nil
        hoveredTip = active
    }

    var arranging = false
    /// Rows the person hid, restored before the first frame. Keeping them in `@State` alone
    /// meant a row they had hidden came back whenever the page was built again, and came
    /// back *first*: it was drawn, then the list was filtered, which is the flash they saw.
    var hidden: Set<String> = UtilityModel.storedHidden
    var order: [String] = UtilityModel.storedOrder

    /// What was arranged last time, read at construction so the first frame is already the
    /// arranged page rather than the page a moment before it.
    static var storedHidden: Set<String> {
        guard !Sample.capturing else { return [] }
        return Set(UserDefaults.standard.stringArray(forKey: Self.hiddenKey) ?? [])
    }

    static var storedOrder: [String] {
        guard !Sample.capturing else { return [] }
        return UserDefaults.standard.stringArray(forKey: Self.orderKey) ?? []
    }

    static let hiddenKey = "passy.utility.hidden"
    static let orderKey = "passy.utility.order"
    var dragId: String?
    var dropTarget: Drop?

    /// Rows whose Month is revealed.
    var open: Set<String> = []
    /// Every cap on the page, by row id: one store, so closing and reopening a line reads
    /// what was saved rather than what was typed.
    var caps: [String: UtilityCap] = [:]

    struct Drop: Equatable {
        var target: String
        var after: Bool
    }

    /// The ring's slices, read on every render like the rows: the ledger arrives after this
    /// model is built, and a let kept the first empty frame forever.
    var contributionsProvider: ((UsageRange) -> [UtilityContribution])?
    private let fixedContributions: [UtilityContribution]
    /// The window the ring and the rows' spend answer for. Kept across launches like the
    /// Usage page's: a window is a decision about what you are reading.
    var contributions: [UtilityContribution] { contributionsProvider?(range) ?? fixedContributions }
    /// The rows, read on every render for the same reason as the ring: this model is built
    /// once, when the page is first laid out, and the cache and the first refresh both land
    /// after that. A stored array kept the first empty frame, which is a machine with five
    /// connections saying "No limits yet" under a ring drawn from its own rows.
    var rowsProvider: ((UsageRange) -> [UtilityRow])?
    private let fixedRows: [UtilityRow]
    var rows: [UtilityRow] { Perf.time("utility.rows") { rowsProvider?(range) ?? fixedRows } }

    /// The ring's window. All-time, not Today: a page that opens empty because today has no
    /// traffic yet reads as a page with no data.
    ///
    /// Backed rather than observed, for the reason the Usage page's is: the assignment a
    /// capture makes is not a choice, and an observer on the property cannot tell it from one.
    var range: UsageRange {
        get { rangeValue }
        set {
            rangeValue = newValue
            newValue.remember(UsageRange.utilityKey)
            // The ring is cut on this side from the complete aggregate, so the page needs no
            // read; the store is told anyway so both pages describe one window.
            onRangeChange?(newValue)
        }
    }
    /// Told when the ring's chip changes.
    var onRangeChange: ((UsageRange) -> Void)?
    private var rangeValue: UsageRange

    /// The line whose bar is drawn with its tip open, as `row:window` or `row:balance`. Only
    /// the snapshot CLI sets it: a hover cannot be photographed otherwise, and the split bar
    /// and its card are the two drawings this page is.
    var previewTip: String?
    /// The row whose cap editor is drawn open, for the same reason.
    var previewCap: String?

    init(
        query: String = "",
        open: String? = nil,
        cut: String? = nil,
        arranging: Bool = false,
        hovered: String? = nil,
        drag: String? = nil,
        tip: String? = nil,
        cap: String? = nil,
        card: String? = nil,
        model: String? = nil,
        range: String? = nil,
        liveContributions: [UtilityContribution] = [],
        liveRows: [UtilityRow] = []
    ) {
        self.query = query
        // Set before anything reads it, and straight into the backing store: a capture's
        // window is a photograph, not a preference.
        rangeValue = range.flatMap(UsageRange.init(rawValue:))
            ?? UsageRange.stored(UsageRange.utilityKey)
            ?? .last7Days
        // The design's own numbers are for captures only. What the page draws in the app is
        // what the gateway recorded: the ring and its headline come from the ledger, and a
        // row only exists for a provider that is actually connected.
        guard Sample.enabled else {
            fixedContributions = liveContributions
            fixedRows = liveRows
            // Every live row carries its own period. The sample branch below seeds this from
            // its rows; skipping it here made each real row inert, with no line under it and
            // nothing a pointer could open.
            for row in liveRows where row.cap != nil {
                caps[row.id] = row.cap
            }
            // Then whatever the person set here, which outranks the row's own period: a budget
            // typed on a row is the only figure on this page somebody chose, and it used to
            // last exactly until the next launch.
            for (id, cap) in BudgetStore.load() {
                caps[id] = cap
            }
            previewTip = tip
            previewCap = cap
            // Everything below this line is the sample branch's, and these return before it.
            // A capture of a live page therefore ignored most of what it was told: `--util-open`
            // opened nothing (which is why the month line's wrap could not be photographed at
            // all) and `--util-arranging` drew a page with no eyes and no grips, so the drag
            // that had stopped working was invisible to every screenshot taken to check it.
            if let open { self.open.insert(open) }
            if let cut, let value = UtilityCut(rawValue: cut) { self.cut = value }
            self.arranging = arranging
            if let hovered { self.hoveredSlice = hovered }
            if let card { cardSel = [card] }
            if let model { modelSel = [model] }
            return
        }

        // The log behind the ring. Ten models, $2.89, 976.67K tokens — the reference's own
        // totals, so the hole and the five visible shares match the design exactly.
        let seedContributions: [UtilityContribution] = [
            .init(id: "sonnet", model: "claude-sonnet-4.5", provider: "Claude Max (you@example.com)", providerMark: "claude", card: "Production", tokens: 312_520, usd: 0.838),
            .init(id: "gpt5codex", model: "gpt-5-codex", provider: "Codex Pro (you@example.com)", providerMark: "openai", card: "Production", tokens: 146_400, usd: 0.520),
            .init(id: "opus", model: "claude-opus-4.1", provider: "Claude Max (you@example.com)", providerMark: "claude", card: "Staging", tokens: 155_320, usd: 0.405),
            .init(id: "kimi", model: "kimi-k2-thinking", provider: "Command Code Pro (you@example.com)", providerMark: "commandcode", card: "Production", tokens: 50_600, usd: 0.202),
            .init(id: "qwen3coder", model: "qwen3-coder", provider: "OpenRouter Passy Mi CLI", providerMark: "openrouter", card: "Production", tokens: 38_500, usd: 0.202),
            .init(id: "gpt5", model: "gpt-5", provider: "Codex Pro (you@example.com)", providerMark: "openai", card: "Staging", tokens: 98_000, usd: 0.166),
            .init(id: "haiku", model: "claude-haiku-4.5", provider: "Claude Max (you@example.com)", providerMark: "claude", card: "Staging", tokens: 61_000, usd: 0.155),
            .init(id: "deepseek", model: "deepseek-v3.2", provider: "Command Code Pro (you@example.com)", providerMark: "commandcode", card: "Production", tokens: 48_000, usd: 0.148),
            .init(id: "qwen3max", model: "qwen3-max", provider: "Command Code Pro (you@example.com)", providerMark: "commandcode", card: "Production", tokens: 36_330, usd: 0.138),
            .init(id: "minimax", model: "minimax-m2", provider: "Command Code Pro (you@example.com)", providerMark: "commandcode", card: "Production", tokens: 30_000, usd: 0.116),
        ]
        fixedContributions = seedContributions

        let claudeSession = UtilityWindow(
            id: "session",
            label: "Session",
            sub: "5h",
            used: 42,
            resetIn: 134,
            models: [
                .init(name: "Opus 4.1", weight: 61, tokens: 214_000),
                .init(name: "Sonnet 4.5", weight: 38, tokens: 132_000),
                .init(name: "Haiku 4.5", weight: 9, tokens: 41_000),
            ]
        )
        let claudeWeek = UtilityWindow(
            id: "week",
            label: "Week",
            sub: "7d",
            used: 18,
            resetIn: 5 * 1_440 + 9 * 60,
            models: [
                .init(name: "Opus 4.1", weight: 24, tokens: 240_000),
                .init(name: "Sonnet 4.5", weight: 17, tokens: 180_000),
                .init(name: "Haiku 4.5", weight: 4, tokens: 38_000),
            ]
        )
        let codexSession = UtilityWindow(
            id: "session",
            label: "Session",
            sub: "5h",
            used: 61,
            resetIn: 96,
            models: [
                .init(name: "gpt-5-codex", weight: 64, tokens: 78_000),
                .init(name: "gpt-5", weight: 45, tokens: 46_000),
                .init(name: "o4-mini", weight: 22, tokens: 9_000),
            ]
        )
        let codexWeek = UtilityWindow(
            id: "week",
            label: "Week",
            sub: "7d",
            used: 94,
            resetIn: 2 * 1_440 + 6 * 60,
            models: [
                .init(name: "gpt-5-codex", weight: 96, tokens: 380_000),
                .init(name: "gpt-5", weight: 91, tokens: 210_000),
                .init(name: "o4-mini", weight: 74, tokens: 44_000),
            ]
        )
        let commandSession = UtilityWindow(
            id: "session",
            label: "Session",
            sub: "5h",
            used: 63,
            resetIn: 2 * 60 + 18,
            models: [
                .init(name: "deepseek-v3.2", weight: 71, tokens: 312_000),
                .init(name: "kimi-k2-thinking", weight: 58, tokens: 240_000),
                .init(name: "qwen3-max", weight: 34, tokens: 96_000),
                .init(name: "minimax-m2", weight: 12, tokens: 38_000),
            ]
        )
        let commandWeek = UtilityWindow(
            id: "week",
            label: "Week",
            sub: "7d",
            used: 41,
            resetIn: 3 * 1_440 + 11 * 60,
            models: [
                .init(name: "deepseek-v3.2", weight: 47, tokens: 1_120_000),
                .init(name: "kimi-k2-thinking", weight: 33, tokens: 780_000),
                .init(name: "qwen3-max", weight: 21, tokens: 300_000),
                .init(name: "minimax-m2", weight: 9, tokens: 120_000),
            ]
        )

        let openRouterModels: [UtilityFigure] = [
            .init(name: "gpt-5", weight: 18.2, tokens: 1_100_000),
            .init(name: "deepseek-v3.2", weight: 12.4, tokens: 500_000),
            .init(name: "qwen3-max", weight: 6.4, tokens: 300_000),
        ]

        let seedRows: [UtilityRow] = [
            UtilityRow(
                id: "claude",
                name: "Claude",
                plan: "Max (you@example.com)",
                mark: .brand("claude"),
                windows: [claudeSession, claudeWeek],
                month: UtilityMonth(
                    spent: 182.40,
                    used: 64,
                    tokens: 1_420_000,
                    models: [
                        .init(name: "Opus 4.1", weight: 96.80, tokens: 754_000),
                        .init(name: "Sonnet 4.5", weight: 71.50, tokens: 557_000),
                        .init(name: "Haiku 4.5", weight: 14.10, tokens: 109_000),
                    ]
                ),
                spent: 0,
                models: []
            ),
            UtilityRow(
                id: "codex",
                name: "Codex",
                plan: "Pro (you@example.com)",
                mark: .brand("openai"),
                windows: [codexSession, codexWeek],
                month: UtilityMonth(
                    spent: 162.19,
                    used: 47,
                    tokens: 1_080_000,
                    models: [
                        .init(name: "gpt-5-codex", weight: 118.40, tokens: 788_000),
                        .init(name: "gpt-5", weight: 31.20, tokens: 208_000),
                        .init(name: "o4-mini", weight: 12.59, tokens: 84_000),
                    ]
                ),
                spent: 0,
                models: []
            ),
            UtilityRow(
                id: "commandcode",
                name: "Command Code",
                plan: "Pro (you@example.com)",
                mark: .brand("commandcode"),
                windows: [commandSession, commandWeek],
                month: UtilityMonth(
                    spent: 96.40,
                    used: 41,
                    tokens: 3_060_000,
                    models: [
                        .init(name: "deepseek-v3.2", weight: 44.80, tokens: 1_520_000),
                        .init(name: "kimi-k2-thinking", weight: 29.60, tokens: 1_120_000),
                        .init(name: "qwen3-max", weight: 15.20, tokens: 300_000),
                        .init(name: "minimax-m2", weight: 6.80, tokens: 120_000),
                    ]
                ),
                spent: 0,
                models: []
            ),
            UtilityRow(
                id: "openrouter",
                name: "OpenRouter",
                plan: "Passy Mi CLI",
                mark: .brand("openrouter"),
                windows: [],
                cap: UtilityCap(limit: 100, interval: .month),
                spent: 37,
                models: openRouterModels
            ),
            // Cards after providers, in the same list and the same row shape: a card is a
            // thing you can cap, so it belongs where caps are set. Its spend is the sum of the
            // usage-based accounts it routes to, so the balance is derived, never stored.
            UtilityRow(
                id: "card-production",
                name: "Production",
                plan: "••••0c58",
                mark: .card,
                windows: [],
                cap: UtilityCap(limit: 40, interval: .month),
                spent: 37,
                models: openRouterModels
            ),
            UtilityRow(
                id: "card-staging",
                name: "Staging",
                plan: "••••5d13",
                mark: .card,
                windows: [],
                cap: UtilityCap(limit: nil, interval: .month),
                spent: 0,
                models: []
            ),
        ]
        fixedRows = seedRows

        for row in rows where row.cap != nil {
            caps[row.id] = row.cap
        }
        commitOrderIfNeeded()

        if let open { self.open.insert(open) }
        if let cut, let value = UtilityCut(rawValue: cut) { self.cut = value }
        self.arranging = arranging
        self.hoveredSlice = hovered
        self.previewTip = tip
        self.previewCap = cap
        if let card { cardSel = [card] }
        if let model { modelSel = [model] }
        popupGate.onChange = { [weak self] in
            self?.applyPopup()
        }

    }

    // MARK: Filtering

    var cardOptions: [String] {
        ["Production", "Staging", "Unassigned"]
    }

    var providerOptions: [String] {
        unique(contributions.map(\.provider))
    }


    var modelOptions: [String] {
        unique(contributions.map(\.model))
    }

    private func unique(_ values: [String]) -> [String] {
        var seen: [String] = []
        for value in values where !seen.contains(value) { seen.append(value) }
        return seen
    }

    func clearFilters() {
        query = ""
        cardSel = []
        providerSel = []
        modelSel = []
        dismissPopup()
    }

    private var searchTerm: String {
        query.trimmingCharacters(in: .whitespacesAndNewlines).lowercased()
    }

    private func matches(_ text: String, _ term: String) -> Bool {
        text.lowercased().contains(term)
    }

    private func rowMatches(_ row: UtilityRow, _ term: String) -> Bool {
        matches(row.name, term)
            || matches(row.plan, term)
            || row.windows.contains { window in
                matches(window.label, term)
                    || window.models.contains { matches($0.name, term) }
            }
            || (row.month?.models.contains { matches($0.name, term) } ?? false)
            || row.models.contains { matches($0.name, term) }
    }

    /// The limits the list draws: narrowed by the search field and by the chips.
    var shownRows: [UtilityRow] {
        let term = searchTerm
        guard !term.isEmpty else { return rows }
        return rows.filter { rowMatches($0, term) }
    }

    private var visible: [UtilityContribution] {
        let term = searchTerm
        return contributions.filter { contribution in
            (cardSel.isEmpty || cardSel.contains(contribution.card))
                && (providerSel.isEmpty || providerSel.contains(contribution.provider))
                && (modelSel.isEmpty || modelSel.contains(contribution.model))
                && (term.isEmpty
                    || matches(contribution.model, term)
                    || matches(contribution.provider, term)
                    || matches(contribution.card, term)
                    || (contribution.card.isEmpty && matches("Unassigned", term)))
        }
    }

    /// Not observed: a colour that had to be recomputed is not news to a view.
    @ObservationIgnored private let paletteMemo = PaletteMemo()

    /// One colour per model, for the whole page.
    ///
    /// Assigned over every model the ledger holds rather than over the models a bar or a card
    /// happens to list, so a model is the same colour in the ring, in a window bar and in the
    /// card that explains it. Assigned per-list, deepseek was pink in the ring and orange in the
    /// month bar directly under it: two colours for one model, three inches apart.
    var palette: [String: Color] {
        paletteMemo.read(ledgerFingerprint) {
            UFmt.modelColours(unique(contributions.map(\.model)))
        }
    }

    /// The colours depend on the set, so the set is the key: the filtered and cut rows the
    /// ring draws do not get to repaint a model when a chip changes.
    private var ledgerFingerprint: Int {
        var hasher = Hasher()
        hasher.combine(contributions.count)
        hasher.combine(contributions.map(\.model).joined(separator: "\u{1}"))
        return hasher.finalize()
    }

    func colour(of model: String) -> Color {
        palette[model] ?? UFmt.modelColour(model)
    }

    /// The slices the ring is made of, under the current cut: the same grouping the list
    /// beside it draws, so a row and its arc are one thing under two drawings.
    var slices: [UtilitySlice] {
        Perf.time("utility.slices") { slicesUncached }
    }

    private var slicesUncached: [UtilitySlice] {
        struct Group {
            var label: String
            var colour: Color
            var usd = 0.0
            var tokens = 0.0
        }

        let rows = visible
        let models = unique(rows.map(\.model))
        let cards = unique(rows.map { $0.card.isEmpty ? "Unassigned" : $0.card })
        let cardColours = UFmt.cardColours(cards)
        let providerColours = UFmt.providerColours(rows.map { ($0.providerMark, $0.provider) })

        var groups: [String: Group] = [:]
        for row in rows {
            let key: String
            var group: Group
            switch cut {
            case .model:
                key = row.model
                group = Group(label: row.model, colour: colour(of: row.model))
            case .card:
                // A request with no card is not a card with no name. It printed a colour
                // square with nothing beside it, which reads as a bug rather than as a
                // request that arrived on the gateway's own key.
                key = row.card.isEmpty ? "Unassigned" : row.card
                group = Group(label: key, colour: cardColours[key] ?? UFmt.cardColour(key))
            case .provider:
                // The account, not the lab: a provider cut answers which subscription is being
                // spent, so the label keeps the brand and the address behind it.
                key = row.provider
                group = Group(
                    label: row.provider,
                    colour: providerColours[row.provider]
                        ?? UFmt.providerColour(row.providerMark, name: row.provider)
                )
            }
            var current = groups[key] ?? group
            current.usd += row.usd
            current.tokens += row.tokens
            groups[key] = current
        }

        struct Slice {
            var id: String
            var label: String
            var colour: Color
            var usd: Double
            var tokens: Double
        }

        var ordered: [Slice] = groups.map { key, value in
            Slice(id: key, label: value.label, colour: value.colour, usd: value.usd, tokens: value.tokens)
        }
        // Ties break by volume, so two models on the same share do not swap places between
        // renders: `50.60K` is more of the ring than `38.50K` even at the same percent.
        ordered.sort { lhs, rhs in
            if lhs.usd == rhs.usd { return lhs.tokens > rhs.tokens }
            return lhs.usd > rhs.usd
        }

        // A cut that spends nothing has no money to divide. Custom endpoints and local
        // models report tokens and a zero cost, and dividing by that dollar total drew an
        // empty ring with every slice at 0% on a machine that had made real requests. The
        // ring falls back to volume, which is the only weight such a ledger has.
        let money = ordered.reduce(0.0) { $0 + $1.usd }
        let weights = ordered.map { money > 0 ? $0.usd : $0.tokens }
        let shares = UFmt.percents(weights)
        let total = weights.reduce(0, +)
        // Four dash units of air between arcs, expressed as a fraction of the whole ring.
        let gap = ordered.count > 1 ? 4.0 / (2 * Double.pi * 48) : 0
        var cursor = 0.0
        var slices: [UtilitySlice] = []
        for (index, slice) in ordered.enumerated() {
            let length = total > 0 ? weights[index] / total : 0
            let start = cursor
            cursor += length
            slices.append(
                UtilitySlice(
                    id: slice.id,
                    label: slice.label,
                    colour: slice.colour,
                    tokens: slice.tokens,
                    usd: slice.usd,
                    share: shares[index],
                    start: CGFloat(start),
                    end: CGFloat(start + max(length - gap, 0.6 / (2 * Double.pi * 48)))
                )
            )
        }
        return slices
    }

    // MARK: Rows

    /// The rows as drawn: data order until something is dragged, then that order, with unseen
    /// rows at the bottom so an account connected later appears at the end.
    var orderedRows: [UtilityRow] {
        let ranked = shownRows.filter { !hidden.contains($0.id) || arranging }
        return ranked.sorted { lhs, rhs in
            let l = order.firstIndex(of: lhs.id) ?? Int.max
            let r = order.firstIndex(of: rhs.id) ?? Int.max
            return l == r ? false : l < r
        }
    }

    /// Committing the order as drawn once makes "not in the list" mean *new*.
    func commitOrderIfNeeded() {
        guard order.isEmpty else { return }
        order = rows.map(\.id)
        saveOrder()
    }

    func place(_ id: String, _ target: String, after: Bool) {
        guard id != target else { return }
        var list = orderWithEveryRow()
        guard let from = list.firstIndex(of: id) else { return }
        list.remove(at: from)
        guard let at = list.firstIndex(of: target) else { return }
        list.insert(id, at: after ? at + 1 : at)
        order = list
        saveOrder()
    }

    /// The saved order with any row missing from it appended, in the order the page draws
    /// them.
    ///
    /// `order` is only written when something is dragged or the panel has never run, so a
    /// connection added afterwards was never in it. `place` then found neither the row under
    /// the finger nor the row it was dropped on and returned without a word: every drag
    /// involving a newly connected account did nothing, which read as arranging being broken
    /// outright. A saved order is a preference about the rows it knows, not a closed list.
    private func orderWithEveryRow() -> [String] {
        var list = order
        let drawn = rows.map(\.id)
        list.removeAll { !drawn.contains($0) }
        for id in drawn where !list.contains(id) {
            list.append(id)
        }
        return list
    }

    func toggleHidden(_ id: String) {
        if hidden.contains(id) { hidden.remove(id) } else { hidden.insert(id) }
        saveHidden()
    }

    /// Written on every change rather than on the next open: a panel that is quit while a
    /// row is hidden has to remember that, and there is no later moment it is guaranteed to
    /// reach.
    func saveHidden() {
        guard !Sample.capturing else { return }
        UserDefaults.standard.set(Array(hidden), forKey: Self.hiddenKey)
    }

    func saveOrder() {
        guard !Sample.capturing else { return }
        UserDefaults.standard.set(order, forKey: Self.orderKey)
    }

    func toggleOpen(_ id: String) {
        guard rows.first(where: { $0.id == id })?.windows.isEmpty == false else { return }
        if open.contains(id) { open.remove(id) } else { open.insert(id) }
    }

    /// The cap a row shows, if it has a balance line at all. A subscription's month is a
    /// window-like line revealed on expand, not a balance, so only a usage key or a card has
    /// one here.
    func cap(for row: UtilityRow) -> UtilityCap? {
        // The row's own period is the fallback, and it has to be: rows arrive through a
        // closure now, after this model was built, so a table seeded once at init is empty
        // for exactly the rows that just appeared.
        caps[row.id] ?? row.cap
    }

    func setCap(_ id: String, _ cap: UtilityCap) {
        caps[id] = cap
        BudgetStore.save(caps)
        // Seam: this is the one write on the page. When the gateway's `limits` land, it lands
        // here — every commit point (debounce, blur, Enter, Escape, interval) arrives at this
        // single call.
    }
}

// MARK: - Budgets

/// The budgets a person set on the page, kept between launches.
///
/// A cap was the one thing on the page typed by hand and the one thing not stored: the seed
/// from each row was a period with no limit, so a `$1 a month` on a connection read back as
/// nothing at all after a relaunch, and the row that had said "Balance 7%" said "Usage".
enum BudgetStore {
    private static let key = "passy.utility.budgets"

    private struct Saved: Codable {
        var limit: Double
        var every: String
    }

    static func load() -> [String: UtilityCap] {
        guard let data = UserDefaults.standard.data(forKey: key),
              let raw = try? JSONDecoder().decode([String: Saved].self, from: data) else { return [:] }
        var out: [String: UtilityCap] = [:]
        for (id, saved) in raw {
            // A cap with no limit is not a cap: it is the row's own period, and storing one
            // would make an untouched row look like a budget somebody set.
            guard saved.limit > 0 else { continue }
            let every = BudgetInterval(rawValue: saved.every) ?? .month
            out[id] = UtilityCap(limit: saved.limit, interval: every)
        }
        return out
    }

    static func save(_ caps: [String: UtilityCap]) {
        var raw: [String: Saved] = [:]
        for (id, cap) in caps {
            guard let limit = cap.limit, limit > 0 else { continue }
            raw[id] = Saved(limit: limit, every: cap.interval.rawValue)
        }
        guard let data = try? JSONEncoder().encode(raw) else { return }
        UserDefaults.standard.set(data, forKey: key)
    }
}

/// What a list of weighted figures comes to, as money.
///
/// The toolkit's own `usd` rounds up, which is right for a single row and wrong for a sum: four
/// rows at a fifth of a cent each are eight tenths of a cent in total, not four cents. Nearest
/// cent, and `<$0.01` rather than `$0.00`, which is the same rule the spend ring's headline
/// follows so the card and the pages cannot disagree about one machine.
@MainActor
private func price(of figures: [UtilityFigure]) -> String? {
    let total = figures.reduce(0) { $0 + $1.weight }
    return total > 0 ? UsageFormat.usd2(total) : nil
}

// MARK: - Formats

enum UFmt {
    /// Counts as the reference writes them: `976.67K`, `1.90M`, `387,000` is the full one.
    ///
    /// Two decimals, always, once a figure has been scaled: the decimals are what say "this
    /// is rounded" — a bare `271K` looks measured to the nearest thousand, and it was not.
    /// Counts below a thousand are exact, so they carry none. Billions because a token total
    /// is unbounded: a figure that outgrew its unit should change unit, not print millions of
    /// them.
    static func compact(_ n: Double) -> String {
        if n >= 1_000_000_000 { return String(format: "%.2fB", n / 1_000_000_000) }
        // Same boundary as the other compact formatter: `999,999` truncated to thousands is
        // `1000.00K`, which is the wrong unit printed to two decimals.
        if n >= 999_995 { return String(format: "%.2fM", n / 1_000_000) }
        if n >= 1_000 { return String(format: "%.2fK", n / 1_000) }
        return String(Int(n.rounded()))
    }

    /// Money on this page, rounded up to the cent.
    ///
    /// Utility answers "what did this seat give me", and a subscription's traffic is made of
    /// fractions of a cent that would print as "$0.00". Rounding up keeps the row honest at
    /// the precision it shows; the trace is where the unrounded figure lives.
    static func usd(_ n: Double) -> String {
        guard n > 0 else { return "$0.00" }
        return String(format: "$%.2f", (n * 100).rounded(.up) / 100)
    }

    /// A row's own money, at the precision the row actually has.
    ///
    /// To the cent, three models at a fifth of a cent each all printed `$0.01`: four rows that
    /// summed to one row's figure read as a broken formatter rather than as four small numbers.
    /// `usdExact` fixes that and overshoots the other way — `$0.001634` is four significant
    /// digits of precision nobody asked for, and in a 196pt card it took the room the model's
    /// name needed. Two significant figures is what a per-model share can honestly claim, and
    /// it fits: `$0.0016`.
    static func usdShare(_ n: Double) -> String {
        guard n > 0 else { return "$0.00" }
        // A cent or more is money in the ordinary sense and reads best in the ordinary form.
        if n > 0, n >= 0.01 { return UsageFormat.usd2(n) }
        // Below the fourth decimal there is nothing to show at this precision, and "$0.00"
        // beside a model it priced is the page saying a priced model was free. The share is
        // small, not zero, and the row says which.
        if n < 0.00005 { return "<$0.0001" }
        var s = String(format: "%.4f", n)
        while s.hasSuffix("0") { s.removeLast() }
        let frac = s.split(separator: ".", omittingEmptySubsequences: false).last.map(String.init) ?? ""
        if frac.count < 2 { s += String(repeating: "0", count: 2 - frac.count) }
        return "$" + s
    }

    /// Money a subscription has been worth: fractions of a cent are the normal size here, and
    /// `$0.00` over sixteen thousand tokens reads as a broken page rather than as a small number.
    static func usdExact(_ n: Double) -> String {
        var s = String(format: "%.6f", n)
        while s.hasSuffix("0") { s.removeLast() }
        let frac = s.split(separator: ".", omittingEmptySubsequences: false).last.map(String.init) ?? ""
        if frac.count < 2 { s += String(repeating: "0", count: 2 - frac.count) }
        return "$" + s
    }

    /// A cap, in whole dollars: `$40`, `$2,220`.
    ///
    /// Money spent carries cents — `$2.39` is a real figure and rounding it would hide the
    /// only thing it measures — but a *limit* is a round number someone chose, and `$40.00`
    /// says a precision that a field which will not accept a cent cannot honour.
    static func limit(_ n: Double) -> String {
        "$" + grouped(Int(n.rounded()))
    }

    /// The same figure inside the field, where a comma would have to be filtered back out on
    /// the next keystroke: digits only.
    static func limitField(_ n: Double) -> String {
        String(Int(n.rounded()))
    }

    /// Thousands, for a limit that reached four figures.
    private static func grouped(_ value: Int) -> String {
        let digits = String(value)
        guard digits.count > 3 else { return digits }
        var out = ""
        for (index, character) in digits.reversed().enumerated() {
            if index > 0 && index % 3 == 0 { out.append(",") }
            out.append(character)
        }
        return String(out.reversed())
    }

    /// A time, not a label. One formatter, so Session and Week cannot disagree about how time
    /// is written: name the largest unit that is not zero, and the next one down beside it.
    static func until(_ minutes: Double) -> String {
        let seconds = max(0, Int((minutes * 60).rounded()))
        let days = seconds / 86_400
        let hours = (seconds % 86_400) / 3_600
        let mins = (seconds % 3_600) / 60
        let secs = seconds % 60
        if days > 0 { return "\(days)d \(hours)h" }
        if hours > 0 { return "\(hours)h \(mins)m" }
        if mins > 0 { return "\(mins)m \(secs)s" }
        return "\(secs)s"
    }

    /// Floor everything, then distribute the remainder by largest fractional part, so the
    /// column and the ring agree and never total 99 or 101.
    static func percents(_ values: [Double]) -> [Int] {
        // A share is a fraction of one whole, so it cannot leave 0...100. This used to hand
        // back whatever the arithmetic produced, and a weight that was not a fraction (a model
        // row's spend, a token count) printed as "13100%" beside a ring of thirteen tokens.
        let safe = values.map { $0.isFinite ? max(0, $0) : 0 }
        let sum = safe.reduce(0, +)
        guard sum > 0 else { return safe.map { _ in 0 } }
        let raw = safe.map { min(100, $0 / sum * 100) }
        var whole = raw.map { Int($0.rounded(.down)) }
        var left = 100 - whole.reduce(0, +)
        let order = raw.enumerated()
            .map { (index: $0.offset, remainder: $0.element - $0.element.rounded(.down)) }
            .sorted { $0.remainder > $1.remainder }
        for item in order where left > 0 {
            whole[item.index] += 1
            left -= 1
        }
        return whole.map { min(100, max(0, $0)) }
    }

    /// Only a real number is a cap; empty, `0` and nonsense all mean no cap — they are written
    /// as no limit, not as `$0.00`.
    static func toLimit(_ amount: String) -> Double? {
        let trimmed = amount.trimmingCharacters(in: .whitespaces)
        guard !trimmed.isEmpty, let value = Double(trimmed), value > 0, value.isFinite else {
            return nil
        }
        return value
    }

    // MARK: Colours

    /// The meter ramp: seven flat steps, not a gradient. Green is spent by a third, and the
    /// steps narrow as they climb, so the last third accelerates.
    static func meterTone(_ used: Int, _ theme: Passy.Theme?) -> Color {
        let ramp = Passy.isLight(theme) ? lightMeter : darkMeter
        let pct = min(100, max(0, used))
        let step = ramp.last { pct >= $0.from } ?? ramp[0]
        return Color(hex: step.colour)
    }

    private struct Meter: Equatable {
        var from: Int
        var colour: UInt32
    }

    private static let lightMeter: [Meter] = [
        .init(from: 0, colour: 0x7ED321),
        .init(from: 34, colour: 0xC1DA14),
        .init(from: 44, colour: 0xF7E00A),
        .init(from: 58, colour: 0xFBB916),
        .init(from: 70, colour: 0xFF9A1F),
        .init(from: 82, colour: 0xFF5D26),
        .init(from: 92, colour: 0xFF2B2B),
    ]

    private static let darkMeter: [Meter] = [
        .init(from: 0, colour: 0x34C759),
        .init(from: 34, colour: 0x7CCE48),
        .init(from: 44, colour: 0xB7D43A),
        .init(from: 58, colour: 0xD2AF3A),
        .init(from: 70, colour: 0xE8913A),
        .init(from: 82, colour: 0xE06D41),
        .init(from: 92, colour: 0xD94F47),
    ]

    /// The series palette: one colour every thirty degrees of hue, mid-tone so it reads at
    /// seven points on either appearance. Ordered by hue, because that order is what lets the
    /// assignment walk away from a colour the chart is already using.
    ///
    /// Twelve is a palette, not a budget. Two series never share a slot, and that sharing was
    /// the bug this replaces: the ring's legend drew `deepseek-v4.1-flash` from two connections
    /// in the same teal, and a third model joined them.
    private static let seriesColours: [UInt32] = [
        0xFB7185, 0xFB923C, 0xFBBF24, 0xA3E635, 0x34D399, 0x2DD4BF,
        0x22D3EE, 0x38BDF8, 0x60A5FA, 0xA78BFA, 0xE879F9, 0xF472B6,
    ]

    /// A model's colour, inside the list it is drawn with.
    static func modelColour(_ name: String) -> Color {
        modelColours([name])[name] ?? Color(hex: 0x94A3B8)
    }

    /// The colours for one chart's models, and no two of them the same.
    ///
    /// A hash alone is not an answer: two names landing on one slot used to be one colour, and
    /// two slots next to each other in hue are one colour at seven points wide. The assignment
    /// is made over the whole list in a stable order, and each name takes the first slot at
    /// least sixty degrees from every colour already on the chart.
    static func modelColours(_ names: [String]) -> [String: Color] {
        assign(Set(names)).mapValues { Color(hex: $0) }
    }

    static func modelColour(_ name: String, _ all: [String]) -> Color {
        let chart = all.isEmpty ? [name] : all
        return modelColours(chart)[name] ?? modelColour(name)
    }

    /// A provider keeps a colour of its own, so the ring does not repaint when the cut changes.
    /// Two custom endpoints share one brand, so they cannot share one colour: the name is
    /// the only thing that tells Passy from OpenCode Go, and the arc should too.
    static func providerColour(_ mark: String, name: String) -> Color {
        providerColours([(mark: mark, name: name)])[name] ?? providerColour(mark)
    }

    /// The colours for one chart's accounts. A brand keeps its colour, because a plan is read
    /// by its colour before its name; the custom endpoints have no brand, so they spread.
    static func providerColours(_ accounts: [(mark: String, name: String)]) -> [String: Color] {
        var out: [String: Color] = [:]
        for account in accounts where account.mark != "custom" {
            out[account.name] = Color(hex: providerHex(account.mark))
        }
        let custom = Set(accounts.filter { $0.mark == "custom" }.map(\.name))
        for (name, hex) in assign(custom) {
            out[name] = Color(hex: hex)
        }
        return out
    }

    private static func providerHex(_ mark: String) -> UInt32 {
        switch mark {
        case "claude": return 0xE4577C
        case "openai": return 0x4F8EF7
        case "cursor": return 0x16B8A6
        case "opencode", "opencode-go": return 0x8B5CF6
        case "openrouter": return 0xF97316
        case "commandcode": return 0x14B8A6
        case "gemini": return 0x38BDF8
        case "xai": return 0x94A3B8
        case "deepseek": return 0x6366F1
        case "groq": return 0xE11D48
        case "mistral": return 0xF59E0B
        case "meta": return 0x22C55E
        case "nvidia": return 0x84CC16
        case "kimi": return 0xEC4899
        case "zai", "glm": return 0xC084FC
        case "custom": return 0xA3E635
        default: return 0x94A3B8
        }
    }

    static func providerColour(_ mark: String) -> Color {
        Color(hex: providerHex(mark))
    }

    /// Cards are named by whoever made them, and every card but Production and Staging used to
    /// draw slate: a ring cut by card was one grey shape. Now every card is a colour of its own.
    static func cardColour(_ name: String) -> Color {
        cardColours([name])[name] ?? Color(hex: 0x94A3B8)
    }

    static func cardColours(_ names: [String]) -> [String: Color] {
        assign(Set(names)).mapValues { Color(hex: $0) }
    }

    /// One colour per name, and no two names sharing one.
    ///
    /// Names are walked in a stable order, so the assignment does not follow the order the rows
    /// arrived in. Each name starts at its own hash and then tries the slots a quarter turn, an
    /// eighth and a sixteenth away in turn: the first one at least sixty degrees from every
    /// colour already handed out wins, and past a dozen series the constraint relaxes to any
    /// slot nobody holds rather than repeating a colour while a free one is in sight.
    private static func assign(_ names: Set<String>) -> [String: UInt32] {
        let count = seriesColours.count
        var used: [Int] = []
        var out: [String: UInt32] = [:]
        for name in names.sorted() {
            let start = Int(hash(colourKey(name)) % UInt64(count))
            var order: [Int] = []
            for stride in [3, 1, 2] {
                for step in 0..<count {
                    let slot = (start + step * stride) % count
                    if !order.contains(slot) { order.append(slot) }
                }
            }
            let slot = order.first { candidate in
                used.allSatisfy { separation($0, candidate) >= 2 }
            } ?? order.first { !used.contains($0) } ?? start
            used.append(slot)
            out[name] = seriesColours[slot]
        }
        return out
    }

    /// How many palette steps apart two slots are, the short way round.
    private static func separation(_ a: Int, _ b: Int) -> Int {
        let distance = abs(a - b)
        return min(distance, seriesColours.count - distance)
    }

    /// What a colour is keyed on: the whole id, lowercased, spaces made dashes. Not the tail of
    /// the id, which is what made one model listed by two connections one colour: those are two
    /// rows on the ring, and they have to be two colours.
    private static func colourKey(_ name: String) -> String {
        name.lowercased().replacingOccurrences(of: " ", with: "-")
    }

    private static func hash(_ text: String) -> UInt64 {
        var value: UInt64 = 5381
        for byte in text.utf8 { value = (value &* 33) &+ UInt64(byte) }
        return value
    }
}
