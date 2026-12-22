import SwiftUI

/// The Usage page: the log, with the money and the tokens that made it, over a period you
/// choose.
///
/// ```
/// ┌ Search by model, trace, request and timeframe ────────────┐
/// [Today v] [Card v] [Provider v] [Agent v] [Model v]
/// ┌ Activity                                      Nov 17 ────┐
/// │ Spend        Input        Output       Requests          │
/// │ $2.39       271.40K      23.71K          23              │
/// │ ▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬  ← 4-kind token strip   │
/// │ 150K ┤        ▁▂▄▆▃▂▁▄▆                                │
/// │  75K ┤   ▂▃▄▅▆▇█                                         │
/// │    0 └────────────────────────────────                  │
/// │      08:00  10:00  12:00  14:00 …                        │
/// └──────────────────────────────────────────────────────────┘
/// ▮ qwen3-coder  ↑21.00K ↓1.80K  [429]   17-11-2026 11:37
///   Unassigned  ↑$0.00 ↓$0.00                        $0.00
///   OpenCode                                        22.80K
///   ▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬▬                       ⌄
/// ```
///
/// Three things make this page what it is:
///
/// - **Everything above the chart is a reduction over exactly the rows below it**, after all
///   filters. A stored summary would drift the moment a chip is touched.
/// - **The chart answers "when", the hover card answers "who"** — stacked by model with no
///   legend, so nothing is aggregated into one block.
/// - **Traces mean three things here** and they are three components: the token strip (four
///   kinds), the span bar under a row (its leaves), and the tree inside an open row.
struct UsageScreen: View {
    @Environment(\.passyTheme) private var theme
    @State private var model: UsageModel
    @FocusState private var focused: Bool

    /// Where the page sends you when there is nothing to show. A card is what makes a
    /// request, so that is the page with the snippet on it.
    var onOpenCards: () -> Void = {}
    /// Told when the window chip changes, so the store asks the gateway for that window
    /// rather than for the rolling preset it used to hardcode.
    var onRange: ((UsageRange) -> Void)?

    init(
        onOpenCards: @escaping () -> Void = {},
        query: String = "",
        range: UsageRange? = nil,
        /// The chip is a request, not only a label: the store fetches the window it names.
        onRange: ((UsageRange) -> Void)? = nil,
        /// What the store says about the rows it could not send. Nil when the list is all of
        /// them, which is the ordinary case.
        pageNote: String? = nil,
        open: String? = nil,
        tip: String? = nil,
        card: String? = nil,
        model: String? = nil,
        requests: [UsageRequest] = UsageRequest.seed,
        rows: (() -> [UsageRequest])? = nil,
        cards: [UsageCard] = UsageCard.seed,
        connectedProviders: [String] = []
    ) {
        self.onOpenCards = onOpenCards
        self.onRange = onRange
        let built = UsageModel(
            query: query,
            range: range,
            open: open,
            tip: tip,
            card: card,
            model: model,
            requests: requests,
            cards: cards,
            connectedProviders: connectedProviders
        )
        // The ledger is read on every render, so a refresh lands without rebuilding the
        // page's own state: filters, the open row and the tip survive it.
        built.requestsProvider = rows
        built.pageNote = pageNote
        _model = State(initialValue: built)
    }

    var body: some View {
        Perf.time("usage.body") { page }
    }

    private var page: some View {
        VStack(alignment: .leading, spacing: 10) {
            field

            // No hint line under the field. The grammar it spelled out is one sentence, and
            // it cost a row of height on every screen the moment you typed: the placeholder
            // already says what the field wants, and the chip says what it read.
            chipRow.liftsOpenChipMenu()

            summaryCard
                .zIndex(model.hoveredBucket != nil || model.hoveredStrip ? 2 : 0)
                .id(PageScrollAnchor.content(for: .tracing))

            // The log hangs off the card the way the Models list hangs off its filters: the
            // first row's own padding is the gap, not a stack gap plus it. One 8pt step, so
            // the chart reads as the header of the list.
            if !model.sortedRows.isEmpty {
                requestList
                    .padding(.top, -8)
            }
        }
        .scrollTargetLayout()
    }

    // MARK: The field

    /// The search takes its own row rather than sharing one with the chips: side by side,
    /// whichever chip did not fit dropped alone onto a second line and read as a mistake. Full
    /// width also suits what gets typed here, which can be a pasted request id — and it is
    /// what the placeholder needs to name all four things a row can be found by.
    private var field: some View {
        HStack(spacing: 7) {
            PageGlyph(symbol: "magnifyingglass", size: 12, weight: .medium)
                .foregroundStyle(PageStyle.ink(theme).opacity(model.query.isEmpty ? 0.34 : 0.55))

            TextField(
                "",
                text: $model.query,
                prompt: Text("Search by model, trace, request and timeframe")
                    .foregroundStyle(PageStyle.ink(theme).opacity(0.36))
            )
            .textFieldStyle(.plain)
            .font(.system(size: 12))
            .foregroundStyle(PageStyle.ink(theme))
            .focused($focused)
            .onExitCommand { model.query = "" }
            .onSubmit { focused = false }
            .onChange(of: model.query) { _, value in
                // Naming a day moves the range chip with it: two controls that answer "when"
                // cannot disagree about which day is on screen.
                guard let day = UsageQuery.parse(value).day else { return }
                model.range = day == 0 ? .today : .yesterday
            }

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
    }

    // MARK: The chips

    /// Five chips in one row: the one that is a *mode* keeps its word, the four that are
    /// filters keep only theirs. No `All` option — a multi-select filters by holding values,
    /// and holding none is All, so there is nothing to say besides which values are held and
    /// the menu's ticks already say that.
    private var chipRow: some View {
        HStack(spacing: 3) {
            PageModeChip(
                title: model.rangeTitle,
                counts: [:],
                options: UsageRange.allCases.map(\.rawValue),
                glyph: nil
            ) { picked in
                guard let next = UsageRange(rawValue: picked) else { return }
                model.range = next
                onRange?(next)
                // The other way round: choosing a preset takes the day out of the search,
                // which is the only reason the two could disagree.
                model.query = UsageScreen.stripDayWords(model.query)
            }

            // The app's one filter chip, which carries a set; the page's facets are sets.
            PageFilterChip(label: "Card", values: model.selectedCards, options: model.cardOptions) {
                model.selectedCards = $0
            }
            PageFilterChip(label: "Provider", values: model.selectedProviders, options: model.providerOptions) {
                model.selectedProviders = $0
            }
            PageFilterChip(label: "Model", values: model.selectedModels, options: model.modelOptions) {
                model.selectedModels = $0
            }

            Spacer(minLength: 0)
        }
    }

    /// A preset is a range, not a date: the word leaves the field with it.
    static func stripDayWords(_ raw: String) -> String {
        raw.split(whereSeparator: { $0 == " " })
            .filter { !["today", "yesterday"].contains($0.lowercased()) }
            .joined(separator: " ")
            .trimmingCharacters(in: .whitespaces)
    }

    // MARK: The card

    private var summaryCard: some View {
        // One step tighter than the reference's own numbers, which were drawn for a page
        // carrying only this card: at 412 wide inside a page that also holds a search field,
        // five chips and a log, 14/20 made the card read as the page rather than as its
        // header, and it pushed the log off the fold. The ratios are the design's, the
        // ceiling is one step lower.
        VStack(alignment: .leading, spacing: 5) {
            HStack(alignment: .firstTextBaseline, spacing: 8) {
                Text("Activity")
                    .font(.system(size: 12.5))
                    .foregroundStyle(PageStyle.ink(theme))
                Spacer(minLength: 8)
                // The date the card is reporting on: a typed day moves it, the chip does not
                // have to agree with the log underneath it.
                Text(model.dayLabel)
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .lineLimit(1)
            }

            // Four figures share one row, so the size is set by the widest of them fitting
            // at 412, not by the reference's 20pt at 430: at 20 "271.40K" ran into
            // "23.71K" with no gap between the columns. 16 keeps every figure on one line
            // with a real gap between the columns, and sits under the page's own type.
            HStack(alignment: .top, spacing: 6) {
                ForEach(Array(model.tiles.enumerated()), id: \.offset) { _, tile in
                    VStack(alignment: .leading, spacing: 2) {
                        Text(tile.label)
                            .font(.system(size: 9.5))
                            .foregroundStyle(PageStyle.muted(theme))
                            .lineLimit(1)
                        Text(tile.value)
                            .font(.system(size: 15, weight: .medium))
                            .foregroundStyle(PageStyle.ink(theme))
                            .monospacedDigit()
                            .lineLimit(1)
                            .minimumScaleFactor(0.86)
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                }
            }

            // Every token kind, one strip: what was sent, what the cache served and took,
            // then what the model wrote. The values live in the hover card, so the strip
            // carries no legend and no permanent text.
            if model.tokenTotal > 0 {
                UsageTokenTrace(
                    kinds: model.kinds,
                    total: model.tokenTotal,
                    on: model.hoveredStrip,
                    onHover: { inside in
                        model.requestStrip(inside)
                    }
                )
                .padding(.top, 2)
                // Its card now opens below the strip, over the chart and the rows under it.
                .zIndex(model.hoveredStrip ? 2 : 0)
            }

            if model.sortedRows.isEmpty {
                // The sentence names the state the page is actually in: no requests at all,
                // none in the chosen window, or none matching the filters. Only the first one
                // has somewhere to go, and the link is that place rather than a sentence about
                // it.
                Group {
                    if model.requests.isEmpty {
                        HStack(spacing: 4) {
                            Text("No requests yet.")
                            Button("Send one") { onOpenCards() }
                                .buttonStyle(.plain)
                                .foregroundStyle(PageStyle.ink(theme).opacity(0.85))
                                .underline()
                                .help("Open Cards")
                        }
                        .foregroundStyle(PageStyle.muted(theme))
                    } else {
                        Text(
                            model.rangeEmpty
                                ? "No requests \(model.parsed.dayPhrase ?? model.range.word)."
                                : "No results."
                        )
                        .foregroundStyle(PageStyle.muted(theme))
                    }
                }
                .multilineTextAlignment(.center)
                .frame(width: 300)
                .font(.system(size: 11.5))
                .frame(maxWidth: .infinity)
                .padding(.vertical, 22)
            } else {
                UsageChart(model: model)
                    .padding(.top, 2)
            }
        }
        .padding(.horizontal, 10)
        .padding(.vertical, 8)
        // Same air as the spend card on Utility: a card the width of the page's column reads
        // as a band, and the log underneath it starts at the column, not at the band.
        .padding(.horizontal, 2)
        .background(PageStyle.fill(theme), in: RoundedRectangle(cornerRadius: 14, style: .continuous))
    }

    // MARK: The log

    private var requestList: some View {
        // Lazy, because the log is a window on the ledger and the ledger can hold thousands
        // of requests. A plain VStack builds every row before the page draws: that is the
        // difference between opening this page and waiting for it.
        LazyVStack(spacing: 0) {
            ForEach(Array(model.sortedRows.enumerated()), id: \.element.id) { index, request in
                if index > 0 {
                    Rectangle()
                        .fill(PageStyle.rule(theme))
                        .frame(height: 0.5)
                }
                UsageRow(request: request, model: model)
                    // The open row's detail is drawn over its neighbours, so the row has to
                    // outrank them; nothing else on the page paints over a list.
                    .zIndex(model.hoveredTrace == request.id ? 2 : 0)
            }
            if let page = model.pageNote {
                Text(page)
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(.top, 10)
            }
        }
    }
}

// MARK: - The token strip

/// The four kinds, one 3pt bar. Shared by the summary and every row, because the per-request
/// strip is a zoom into the summary's: a bar that explains itself one screen above but not
/// where it is drawn reads as broken.
struct UsageStrip: View {
    @Environment(\.passyTheme) private var theme
    var kinds: [UsageKind]
    var total: Double

    var body: some View {
        GeometryReader { proxy in
            let shown = kinds.filter { $0.value > 0 }
            let gaps = CGFloat(max(0, shown.count - 1)) * 1.5
            let usable = max(0, proxy.size.width - gaps)
            HStack(spacing: 1.5) {
                ForEach(shown) { kind in
                    Rectangle()
                        .fill(kind.colour)
                        .frame(width: total > 0 ? usable * (kind.value / total) : 0)
                }
            }
        }
        .frame(height: 3)
        .background(PageStyle.track(theme))
        .clipShape(Capsule())
    }
}

/// The strip and the card that names each kind, in one gesture.
///
/// The card's percentages come from `UsageFormat.percents`, so the four always sum to 100 —
/// including the span bar, which the prototype rounded one by one and left at 99.
struct UsageTokenTrace: View {
    var kinds: [UsageKind]
    var total: Double
    var on: Bool
    var onHover: (Bool) -> Void
    /// The strip and its card are two targets with one hold, for the same reason the chart's
    /// column and card are: the card hangs below the strip with a gap between, so the pointer
    /// leaves the strip before it reaches the card.
    @State private var hold = HoverHold()

    private var shares: [Int] { UsageFormat.percents(kinds.map(\.value), total: total) }

    var body: some View {
        UsageStrip(kinds: kinds, total: total)
            .overlay(alignment: .top) {
                UsageTipCard(width: 188, title: "Tokens") {
                    ForEach(Array(kinds.enumerated()), id: \.element.id) { index, kind in
                        UsageTipRow(
                            colour: kind.colour,
                            label: kind.label,
                            value: UsageFormat.compact(kind.value),
                            share: "\(shares[index])%"
                        )
                    }
                } footer: {
                    UsageTipTotal(label: "Total", value: UsageFormat.compact(total))
                }
                // Open below the strip, so the card never covers the summary above it and the
                // pointer can travel straight down into the rows and scroll them.
                .alignmentGuide(.top) { $0[.top] - 8 }
                .compositingGroup()
                .opacity(on ? 1 : 0)
                // The card counts as its own target while it is on screen, so the plot behind
                // it cannot open a card of its own when the pointer crosses onto it.
                .allowsHitTesting(on)
                .onHover { inside in
                    if inside {
                        hold.enter(.card)
                        onHover(true)
                    } else {
                        hold.leave(.card)
                    }
                }
            }
            .padding(.vertical, 7)
            .contentShape(Rectangle())
            .onHover { inside in
                if inside {
                    hold.enter(.row)
                    onHover(true)
                } else {
                    hold.leave(.row)
                }
            }
            .onChange(of: hold.inside) { _, inside in
                onHover(inside)
            }
    }
}

// MARK: - The chart

/// Tokens over time, stacked **by model**.
///
/// The bars answer "when"; the hover card answers "who". Nothing is aggregated into a single
/// block, which was the original complaint about the reference.
private struct UsageChart: View {
    @Environment(\.passyTheme) private var theme
    var model: UsageModel
    @State private var plotWidth: CGFloat = 358
    @State private var hoverIndex: Int?

    private var buckets: [UsageBucket] { model.chart.buckets }
    private var peak: Double {
        UsageFormat.niceCeil(buckets.map(\.total).max() ?? 1)
    }
    /// At most ~8 labels whatever the span: 24 hours label every 3rd, 17 days every 3rd,
    /// 7 days every one. Previously only the hourly view wrapped, so a month ran all 17
    /// `Nov N` labels into each other.
    private var labelEvery: Int { max(1, Int(ceil(Double(buckets.count) / 8))) }

    /// The reference plots 96 for a page carrying nothing but this card. A screenshot of the
    /// populated page showed the card eating a third of the panel, so the plot drops to 80:
    /// the bars still have three gridlines and a whole day of buckets, and the log underneath
    /// is what the page is actually for.
    private let height: CGFloat = 72
    /// The axis sits four points under the plot and its 8.5pt type is another ten tall. A
    /// card placed under the plot leaves that whole line readable above it.
    private let axisGap: CGFloat = 4
    private let axisHeight: CGFloat = 10

    var body: some View {
        HStack(alignment: .top, spacing: 6) {
            // The axis is peak, half, zero — sized to its widest tick. Round ceilings, so they
            // are written as round numbers: `150K`, never `150.00K`.
            VStack(alignment: .trailing, spacing: 0) {
                Text(UsageFormat.kfmt(peak))
                Spacer(minLength: 0)
                Text(UsageFormat.kfmt(peak / 2))
                Spacer(minLength: 0)
                Text("0")
            }
            .font(.system(size: 8))
            .foregroundStyle(PageStyle.muted(theme))
            .monospacedDigit()
            .frame(width: 26, height: height, alignment: .trailing)

            VStack(alignment: .leading, spacing: 4) {
                plot
                axis
            }
        }
    }

    private var plot: some View {
        ZStack(alignment: .bottom) {
            // The axis sits at z 0 and the bars above it, because a positioned element paints
            // over in-flow content: without this the rules cut a light line through the bars.
            VStack(spacing: 0) {
                Rectangle().fill(PageStyle.rule(theme)).frame(height: 0.5)
                Spacer(minLength: 0)
                Rectangle().fill(PageStyle.rule(theme)).frame(height: 0.5)
                Spacer(minLength: 0)
                Rectangle().fill(PageStyle.rule(theme)).frame(height: 0.5)
            }

            HStack(alignment: .bottom, spacing: 2) {
                ForEach(Array(buckets.enumerated()), id: \.element.id) { index, bucket in
                    column(bucket, index: index)
                }
            }
            .frame(maxWidth: .infinity, maxHeight: .infinity, alignment: .bottom)
            .contentShape(Rectangle())
            .onContinuousHover { phase in
                switch phase {
                case .active(let point):
                    guard plotWidth > 0, !buckets.isEmpty else { return }
                    let stride = (plotWidth + 2) / CGFloat(buckets.count)
                    let index = min(max(Int(point.x / stride), 0), buckets.count - 1)
                    guard hoverIndex != index else { return }
                    hoverIndex = index
                    model.holdBucket(index)
                case .ended:
                    guard let index = hoverIndex else { return }
                    hoverIndex = nil
                    model.releaseBucket(index)
                }
            }
        }
        .frame(height: height)
        .background {
            GeometryReader { proxy in
                Color.clear
                    .onAppear { plotWidth = proxy.size.width }
                    .onChange(of: proxy.size.width) { _, width in plotWidth = width }
            }
        }
        .overlay(alignment: .topLeading) {
            // An empty bucket has nothing to name, so it opens no card. The reference does
            // the same: pointing at a gap should not report "Total 0".
            if let index = model.hoveredBucket,
               buckets.indices.contains(index),
               !buckets[index].slices.isEmpty {
                tip(buckets[index], index: index)
            }
        }
    }

    /// One bucket: a column that fills on hover, and the stack inside it.
    private func column(_ bucket: UsageBucket, index: Int) -> some View {
        ZStack(alignment: .bottom) {
            RoundedRectangle(cornerRadius: 2, style: .continuous)
                .fill(model.hoveredBucket == index ? PageStyle.fill(theme) : Color.clear)

            VStack(spacing: 0) {
                if bucket.slices.isEmpty {
                    // An empty bucket still keeps its slot, so the axis reads as time.
                    Rectangle()
                        .fill(PageStyle.track(theme))
                        .frame(height: 2)
                        .clipShape(RoundedRectangle(cornerRadius: 1))
                } else {
                    // Reversed so the largest model sits on the baseline.
                    ForEach(Array(bucket.slices.reversed().enumerated()), id: \.element.id) { position, slice in
                        Rectangle()
                            .fill(UsagePalette.model(slice.model, all: model.models))
                            .frame(height: max(1.5, slice.value / peak * height))
                            .clipShape(
                                position == 0
                                    ? UnevenRoundedRectangle(
                                        topLeadingRadius: 2, bottomLeadingRadius: 0,
                                        bottomTrailingRadius: 0, topTrailingRadius: 2
                                    )
                                    : UnevenRoundedRectangle()
                            )
                    }
                }
            }
        }
        // The highlight is the bar's own track, not the whole slot: a full-width stripe
        // reads as a selected column of the axis, which is a different claim from "this bar
        // is under the pointer". The slot still takes the hover, so the target stays full
        // height and full width.
        .frame(maxWidth: 14)
        .frame(maxWidth: .infinity)
    }

    /// The axis is the same grid as the bars: each label centred on its own column and allowed
    /// to run into the empty ones beside it, because `00:00` is wider than a 16pt bucket and
    /// truncating it to `0…` is what made the axis unreadable.
    private var axis: some View {
        HStack(spacing: 2) {
            ForEach(Array(buckets.enumerated()), id: \.element.id) { index, bucket in
                Text(index % labelEvery == 0 ? bucket.label : " ")
                    .font(.system(size: 8.5))
                    .foregroundStyle(PageStyle.muted(theme))
                    .monospacedDigit()
                    .lineLimit(1)
                    .fixedSize()
                    .frame(maxWidth: .infinity)
            }
        }
    }

    /// The card opens below the chart, not above it and not on top of it.
    ///
    /// Above the plot it covered the search field, the filter chips and the summary it was
    /// explaining, and near the top of the panel it had nowhere left to go. Below the axis
    /// it stays inside the page's reading order, leaves every bar readable, and gives the
    /// pointer a straight path down into the list it can scroll. Horizontally it stays
    /// inside the plot.
    private func tip(_ bucket: UsageBucket, index: Int) -> some View {
        let centre = (CGFloat(index) + 0.5) / CGFloat(max(1, buckets.count)) * plotWidth
        let x = min(max(0, centre - 106), max(0, plotWidth - 212))

        // The models that spent the most, in a list five rows tall that scrolls past that.
        // The card is anchored below the chart's axis, so a day with twenty models stays a
        // readable, scrollable list instead of growing upward off the panel.
        let rows = bucket.slices.sorted { $0.value > $1.value }

        return UsageTipCard(width: 212, title: bucket.stamp) {
            UsageTipList(rows: rows, all: model.models)
        } footer: {
            UsageTipTotal(
                label: "Total",
                value: UsageFormat.compact(bucket.total),
                money: UsageFormat.usd2(bucket.spent)
            )
        }
        .offset(x: x, y: height + axisGap + axisHeight + 8)
        // The card is part of the target, not a picture of it: the pointer has to cross the gap
        // below the axis to reach it, and it has to stay a target while the list inside it is
        // being scrolled.
        .onHover { inside in
            if inside {
                model.holdCard(index)
            } else {
                model.releaseCard(index)
            }
        }
    }
}

// MARK: - Tooltip parts

/// The models a bucket is made of: five rows tall, scrollable past that.
///
/// The height is the reason this is a list rather than the rows: the card is anchored
/// below the chart, so it may grow only so far before it runs off the panel. Five rows
/// fit, and the wheel reads the rest without the card moving.
private struct UsageTipList: View {
    @Environment(\.passyTheme) private var theme
    var rows: [UsageSlice]
    var all: [String]
    /// One row: the swatch, a 10pt line, and the 3pt gap under it. Measured with the slack
    /// the fifth row needs: at 15.5 the last row's descenders were cut by the frame and the
    /// card read as a list that had been sliced, which is worse than a shorter list.
    private let rowHeight: CGFloat = 17
    private let visibleRows = 5

    var body: some View {
        let height = min(CGFloat(rows.count), CGFloat(visibleRows)) * rowHeight
        let more = rows.count > visibleRows
        VStack(alignment: .trailing, spacing: 2) {
            ScrollView(.vertical) {
                VStack(alignment: .leading, spacing: 3) {
                    ForEach(rows) { slice in
                        UsageTipRow(
                            colour: UsagePalette.model(slice.model, all: all),
                            label: slice.model,
                            value: UsageFormat.compact(slice.value),
                            share: nil,
                            money: UsageFormat.usd2(slice.usd)
                        )
                    }
                }
                .padding(.trailing, 2)
            }
            .frame(height: height)
            // Shown only when there is something below the fold: a permanent scrollbar beside
            // five rows claimed the list was longer than it is.
            .scrollIndicators(more ? .visible : .never)
            // The list scrolls, so the count is not a substitute for the rows any more: it is
            // what says how many there are beyond the five that fit, without hiding one.
            if more {
                Text("\(rows.count) models, scroll for more")
                    .font(.system(size: 9))
                    .foregroundStyle(PageStyle.muted(theme))
            }
        }
    }
}

/// The card a hover opens: a pill naming what is hovered, one row per part, and the total.
///
/// 188 wide for a trace, 212 for a bucket. The shadow belongs to the card's own background
/// shape, not to the overlay: an outer shadow gets its own layer, which composites under the
/// siblings the card is meant to cover.
struct UsageTipCard<Content: View, Footer: View>: View {
    @Environment(\.passyTheme) private var theme
    var width: CGFloat
    var title: String
    var content: () -> Content
    var footer: () -> Footer

    init(
        width: CGFloat,
        title: String,
        @ViewBuilder content: @escaping () -> Content,
        @ViewBuilder footer: @escaping () -> Footer
    ) {
        self.width = width
        self.title = title
        self.content = content
        self.footer = footer
    }

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            Text(title)
                .font(.system(size: 10.5, weight: .semibold))
                .foregroundStyle(PageStyle.onInk(theme))
                .padding(.horizontal, 8)
                .padding(.vertical, 3)
                .background(PageStyle.ink(theme), in: RoundedRectangle(cornerRadius: 7, style: .continuous))
                .padding(.bottom, 8)

            VStack(alignment: .leading, spacing: 3) {
                content()
            }

            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(height: 0.5)
                .padding(.top, 8)
                .padding(.bottom, 6)

            footer()
        }
        .padding(10)
        .frame(width: width, alignment: .leading)
        .background {
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .fill(PageStyle.solidCard(theme))
                .shadow(color: .black.opacity(0.28), radius: 15, y: 10)
        }
        .overlay {
            RoundedRectangle(cornerRadius: 12, style: .continuous)
                .strokeBorder(PageStyle.rule(theme), lineWidth: 0.5)
        }
        // The card's whole rectangle belongs to the card. Without this the rounded corners
        // were holes through which the strip behind could still be hovered, which opened its
        // card while this one was open.
        .contentShape(Rectangle())
    }
}

struct UsageTipRow: View {
    @Environment(\.passyTheme) private var theme
    var colour: Color
    var label: String
    var value: String
    var share: String?
    var money: String?

    var body: some View {
        HStack(spacing: 6) {
            Capsule()
                .fill(colour)
                .frame(width: 3, height: 13)
            Text(label)
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.ink(theme))
                .lineLimit(1)
                .truncationMode(.tail)
            Spacer(minLength: 2)
            Text(value)
                .font(.system(size: 10.5))
                .foregroundStyle(PageStyle.ink(theme))
                .monospacedDigit()
                .lineLimit(1)
            if let money {
                Text(money)
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))
                    .monospacedDigit()
                    .lineLimit(1)
                    .frame(width: 38, alignment: .trailing)
            }
            if let share {
                Text(share)
                    .font(.system(size: 10))
                    .foregroundStyle(PageStyle.muted(theme))
                    .monospacedDigit()
                    .lineLimit(1)
                    .frame(width: 26, alignment: .trailing)
            }
        }
    }
}

struct UsageTipTotal: View {
    @Environment(\.passyTheme) private var theme
    var label: String
    var value: String
    var money: String?

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(label)
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.ink(theme))
            Spacer(minLength: 4)
            Text(value)
                .font(.system(size: 11))
                .foregroundStyle(PageStyle.ink(theme))
                .monospacedDigit()
            if let money {
                Text(money)
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.muted(theme))
                    .monospacedDigit()
                    .frame(width: 38, alignment: .trailing)
            }
        }
    }
}

// MARK: - One request

private struct UsageRow: View {
    @Environment(\.passyTheme) private var theme
    var request: UsageRequest
    var model: UsageModel

    private var expanded: Bool { model.openRow == request.id }
    private var traceHovered: Bool { model.hoveredTrace == request.id }

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            HStack(alignment: .center, spacing: 10) {
                // The three lines are one target: the design's row opens wherever the
                // block is, and a name that does nothing beside a line that toggles reads
                // as two different rows.
                Button { toggle() } label: {
                    VStack(alignment: .leading, spacing: 1.5) {
                        header
                        ifLine
                    }
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help(expanded ? "Hide trace \(request.id)" : "Show trace \(request.id)")

                rightStack
            }

            // The request's own trace, drawn from the leaves only. It runs the full width of
            // the row: indented under the name it started mid-air, and a bar that floats is a
            // bar you read as decoration rather than as the timeline of the line above it.
            HStack(spacing: 6) {
                UsageTraceBar(request: request, model: model)
                Button {
                    toggle()
                } label: {
                    PageGlyph(symbol: "chevron.down", size: 11, weight: .semibold)
                        .foregroundStyle(PageStyle.muted(theme))
                        .rotationEffect(expanded ? .degrees(180) : .zero)
                        .frame(width: 16, height: 16)
                        .contentShape(Rectangle())
                }
                .buttonStyle(.plain)
                .help(expanded ? "Hide trace \(request.id)" : "Show trace \(request.id)")
            }
            .zIndex(traceHovered ? 1 : 0)

            if expanded {
                UsageTraceDetail(request: request, model: model)
                    .frame(maxWidth: .infinity, alignment: .leading)
            }
        }
        .frame(maxWidth: .infinity, alignment: .leading)
        .padding(.vertical, 7)
    }

    private func toggle() {
        model.openRow = expanded ? nil : request.id
    }

    /// The mark leads the name because it names **the agent**, which the row can say nowhere
    /// else — the provider is already the card's job and the account's brand.
    private var header: some View {
        HStack(spacing: 6) {
            mark
            Text(request.model)
                .font(.system(size: 11.5))
                .foregroundStyle(PageStyle.ink(theme))
                .lineLimit(1)
                .truncationMode(.tail)
            HStack(spacing: 5) {
                UsageFlow(direction: .in, text: UsageFormat.compact(request.prompt))
                UsageFlow(direction: .out, text: UsageFormat.compact(request.tout))
            }
            // The total, behind the two halves it is the sum of. It sat under the price on a
            // third line, which the row spent a whole line on to print one number.
            Text(UsageFormat.compact(request.tokens))
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
                .monospacedDigit()
                .lineLimit(1)
                .help("\(UsageFormat.compact(request.tokens)) tokens in and out")
            if let status = request.status {
                Text("\(status)")
                    .font(.system(size: 10))
                    .foregroundStyle(Passy.amber)
                    .padding(.horizontal, 4)
                    .padding(.vertical, 1)
                    .background(Passy.amber.opacity(0.2), in: RoundedRectangle(cornerRadius: 4))
            }
            Spacer(minLength: 0)
        }
    }

    private var mark: some View {
        ConnectionsMark(kind: .brand(request.mark), size: PageRowMetrics.mark)
            .frame(width: PageRowMetrics.mark, height: PageRowMetrics.mark)
    }

    /// The card the request was routed through, followed by what the two halves of the bill
    /// came to. The line is also the row's text toggle, so the whole row reads as a disclosure.
    private var ifLine: some View {
        HStack(spacing: 5) {
            if let card = model.cardName(of: request) {
                Text(card)
                    .lineLimit(1)
                    .truncationMode(.tail)
            }
            HStack(spacing: 4) {
                // The halves are the exact bill, with every zero: the row's total on the right
                // is the one that rounds, because the total is what a person compares.
                UsageFlow(direction: .in, text: UsageFormat.usdExact(request.split.input))
                UsageFlow(direction: .out, text: UsageFormat.usdExact(request.split.output))
            }
            Spacer(minLength: 0)
        }
        .font(.system(size: 10))
        .foregroundStyle(PageStyle.muted(theme))
    }

    /// One right-aligned stack: when it happened, what it cost. The date sits directly over
    /// the price, so the column reads top to bottom at the same edge.
    private var rightStack: some View {
        VStack(alignment: .trailing, spacing: 2) {
            Text("\(UsageClock.stamp(request.day, model.calendar)) \(UsageFormat.clock(request.at))")
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
                .monospacedDigit()
                .lineLimit(1)
            Text(UsageFormat.usd2(request.usd))
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.ink(theme))
                .monospacedDigit()
                .lineLimit(1)
        }
        .fixedSize(horizontal: true, vertical: false)
    }
}

/// A number's direction, said with an arrow instead of a word: ↑ went in, ↓ came back. Two
/// arrows read faster than "in"/"out" at 10pt.
struct UsageFlow: View {
    @Environment(\.passyTheme) private var theme
    enum Direction { case `in`, out }
    var direction: Direction
    var text: String

    var body: some View {
        HStack(spacing: 1) {
            PageGlyph(
                symbol: direction == .in ? "arrow.up" : "arrow.down",
                size: 9,
                weight: .bold
            )
            .opacity(0.7)
            Text(text)
        }
        // The size is set here, not inherited: the row's header line carries no font of its
        // own, so these two figures were drawn at the default body size and stood a step
        // taller than the name they follow.
        .font(.system(size: 10))
        // Coloured here rather than inherited: `primary` in the hosting view is the window's
        // label colour, which is white on the light panel — a flow with no style of its own
        // was drawn white on white and read as a missing number.
        .foregroundStyle(PageStyle.muted(theme))
        .monospacedDigit()
        .fixedSize()
        .accessibilityLabel("\(text) \(direction == .in ? "in" : "out")")
    }
}

// MARK: - The span bar

/// A request's trace, drawn: one block per **leaf**, in proportion to how long it took.
///
/// The strip under a row used to be the token split, which is a count, not a trace: an AI
/// request is queue, prompt, provider, then stream, and the only honest bar is one whose
/// widths are those spans' durations. It opens the same way the token strip does.
private struct UsageTraceBar: View {
    @Environment(\.passyTheme) private var theme
    var request: UsageRequest
    var model: UsageModel
    /// The bar and its card are two targets with one hold: the card hangs below the bar, so
    /// a pointer crossing onto it must keep this trace open and must not let another trace
    /// behind the card open its own.
    @State private var hold = HoverHold()

    private var leaves: [UsageSpan] { request.spans.leaves }
    private var total: Double { max(1, leaves.reduce(0) { $0 + $1.ms }) }
    private var on: Bool { model.hoveredTrace == request.id }
    private var shares: [Int] { UsageFormat.percents(leaves.map(\.ms), total: total) }

    var body: some View {
        bar
            .overlay(alignment: .topLeading) {
                UsageTipCard(width: 188, title: "Tokens") {
                    ForEach(Array(leaves.enumerated()), id: \.element.id) { index, leaf in
                        UsageTipRow(
                            colour: leaf.colour,
                            label: leaf.label,
                            value: UsageFormat.ms(leaf.ms),
                            share: "\(shares[index])%"
                        )
                    }
                } footer: {
                    UsageTipTotal(label: "Total", value: UsageFormat.ms(total))
                }
                .alignmentGuide(.top) { $0[.top] - 8 }
                .compositingGroup()
                .opacity(on ? 1 : 0)
                .allowsHitTesting(on)
                .onHover { inside in
                    if inside {
                        hold.enter(.card)
                        model.requestTrace(request.id, true)
                    } else {
                        hold.leave(.card)
                    }
                }
            }
            .padding(.vertical, 7)
            .contentShape(Rectangle())
            .onHover { inside in
                if inside {
                    hold.enter(.row)
                    model.requestTrace(request.id, true)
                } else {
                    hold.leave(.row)
                }
            }
            .onChange(of: hold.inside) { _, inside in
                model.requestTrace(request.id, inside)
            }
    }

    private var bar: some View {
        GeometryReader { proxy in
            let gaps = CGFloat(max(0, leaves.count - 1)) * 1.5
            let usable = max(0, proxy.size.width - gaps)
            HStack(spacing: 1.5) {
                ForEach(leaves) { leaf in
                    Rectangle()
                        .fill(leaf.colour)
                        .frame(width: usable * (leaf.ms / total))
                }
            }
        }
        .frame(height: 3)
        .background(PageStyle.track(theme))
        .clipShape(Capsule())
    }
}

// MARK: - The expanded request

/// One request's trace: the spans nested the way they ran, the totals, the counts the bar no
/// longer carries, and the two facts a bar cannot say — what sent it and which request it is.
private struct UsageTraceDetail: View {
    @Environment(\.passyTheme) private var theme
    var request: UsageRequest
    var model: UsageModel

    private var root: UsageSpan { request.spans }

    var body: some View {
        VStack(alignment: .leading, spacing: 6) {
            UsageSpanTree(node: root, depth: 0)

            rule
            HStack {
                Text("Total")
                Spacer(minLength: 8)
                Text(UsageFormat.ms(root.total))
                    .foregroundStyle(PageStyle.ink(theme))
                    .monospacedDigit()
            }
            .font(.system(size: 10.5))
            .foregroundStyle(PageStyle.muted(theme))

            rule
            VStack(alignment: .leading, spacing: 3) {
                ForEach(model.kinds(of: request).filter { $0.value > 0 }) { kind in
                    HStack(spacing: 8) {
                        Capsule()
                            .fill(kind.colour)
                            .frame(width: 3, height: 9)
                        Text(kind.label)
                            .font(.system(size: 10.5))
                            .foregroundStyle(PageStyle.muted(theme))
                        Spacer(minLength: 4)
                        Text(UsageFormat.compact(kind.value))
                            .font(.system(size: 10.5))
                            .foregroundStyle(PageStyle.ink(theme))
                            .monospacedDigit()
                    }
                }
            }

            rule
            labelled("Cost") {
                Text(UsageFormat.usdExact(request.usd))
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.ink(theme))
                    .monospacedDigit()
            }
            labelled("Trace ID") {
                HStack(spacing: 4) {
                    Text(request.id)
                        .font(.system(size: 10.5))
                        .foregroundStyle(PageStyle.ink(theme))
                        .monospacedDigit()
                        .lineLimit(1)
                    copyButton(
                        key: "\(request.id):id",
                        system: "doc.on.doc",
                        hint: "Copy trace ID"
                    ) {
                        model.copy(request.id, key: "\(request.id):id")
                    }
                }
            }
            if let endpoint = model.endpoint(for: request), let link = endpoint.link(for: request.id) {
                labelled("Trace link") {
                    HStack(spacing: 4) {
                        Text(link.replacingOccurrences(of: "^https?://", with: "", options: .regularExpression))
                            .font(.system(size: 10.5))
                            .foregroundStyle(PageStyle.ink(theme))
                            .monospacedDigit()
                            .lineLimit(1)
                        copyButton(
                            key: "\(request.id):link",
                            system: "link",
                            hint: "Copy trace link on \(endpoint.name)"
                        ) {
                            model.copy(link, key: "\(request.id):link")
                        }
                    }
                }
            }
        }
        .padding(.top, 6)
        .overlay(alignment: .top) {
            Rectangle()
                .fill(PageStyle.rule(theme))
                .frame(maxWidth: .infinity)
                .frame(height: 0.5)
        }
        .frame(maxWidth: .infinity, alignment: .leading)
    }

    /// A full-width hairline. Given its width explicitly, because a `VStack` sizes a flexible
    /// child to the width its *other* children settled at: without this the rules stopped
    /// where the span tree did and the sections below had no separator beside their values.
    private var rule: some View {
        Rectangle()
            .fill(PageStyle.rule(theme))
            .frame(maxWidth: .infinity)
            .frame(height: 0.5)
    }

    private func labelled<Content: View>(
        _ title: String,
        @ViewBuilder content: () -> Content
    ) -> some View {
        HStack(alignment: .firstTextBaseline, spacing: 8) {
            Text(title)
                .font(.system(size: 10.5))
                .foregroundStyle(PageStyle.muted(theme))
                .fixedSize()
            Spacer(minLength: 4)
            content()
        }
    }

    /// Two facts, two copies: the id identifies the trace, the link opens it on the source
    /// that holds it. Neither guesses from the other, so each has its own tick.
    private func copyButton(
        key: String,
        system: String,
        hint: String,
        action: @escaping () -> Void
    ) -> some View {
        Button(action: action) {
            Group {
                if model.copied == key {
                    PageGlyph(symbol: "checkmark", size: 10, weight: .bold)
                        .foregroundStyle(PageStyle.green(theme))
                } else {
                    PageGlyph(symbol: system, size: 10, weight: .medium)
                        .foregroundStyle(PageStyle.muted(theme))
                }
            }
            .frame(width: 16, height: 16)
            .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        .help(hint)
    }
}

/// The tree: a chip and a label per span, children under one hairline.
///
/// A parent reads as its whole subtree, the way a trace reports it, so the duration shown is
/// the subtree total — not the node's own overhead, which is what the bar's leaves carry.
private struct UsageSpanTree: View {
    @Environment(\.passyTheme) private var theme
    var node: UsageSpan
    var depth: Int

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            HStack(spacing: 8) {
                RoundedRectangle(cornerRadius: 2, style: .continuous)
                    .fill(node.colour)
                    .frame(width: 8, height: 8)
                Text(node.label)
                    .font(.system(size: 10.5))
                    .foregroundStyle(PageStyle.ink(theme))
                    .lineLimit(1)
                    .truncationMode(.tail)
                Spacer(minLength: 6)
                HStack(spacing: 3) {
                    PageGlyph(symbol: "clock", size: 9, weight: .semibold)
                    Text(UsageFormat.ms(node.total))
                }
                .font(.system(size: 10))
                .foregroundStyle(PageStyle.muted(theme))
                .monospacedDigit()
                .fixedSize()
            }
            .padding(.vertical, 2)

            if !node.children.isEmpty {
                HStack(alignment: .top, spacing: 10) {
                    // One hairline border, offset 3pt, and the indent is 10pt beyond it.
                    Rectangle()
                        .fill(PageStyle.rule(theme))
                        .frame(width: 0.5)
                        .frame(maxHeight: .infinity)
                    VStack(alignment: .leading, spacing: 0) {
                        ForEach(node.children) { child in
                            UsageSpanTree(node: child, depth: depth + 1)
                        }
                    }
                }
                .padding(.leading, 3)
            }
        }
    }
}
