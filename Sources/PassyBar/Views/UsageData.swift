import Foundation
import SwiftUI

// MARK: - Numbers, as this page writes them

/// The page's formats, all taking a number and never a formatted string.
///
/// The chart, the strip, the tooltips, the tiles and the log print the same figures, so they
/// have to run the same arithmetic: a format that took a string would let two of them disagree
/// about a rounding without leaving a trace.
enum UsageFormat {
    /// `2.39M`, `271.40K`, `780`. Two decimals, always, once a figure has been scaled: the
    /// decimals are what say "this is rounded", and a bare `271K` would look measured to the
    /// nearest thousand. Counts below a thousand are exact, so they carry none.
    static func compact(_ n: Double) -> String {
        if n >= 999_995 { return String(format: "%.2fM", n / 1_000_000) }
        if n >= 1_000 { return String(format: "%.2fK", n / 1_000) }
        return String(Int(n.rounded()))
    }

    /// One decimal, and only when it carries information: `474.7K`, `666K`, `3K`.
    static func onePlus(_ v: Double) -> String {
        var s = String(format: "%.1f", v)
        if s.hasSuffix(".0") { s.removeLast(2) }
        return s
    }

    /// An axis tick: round numbers only, so the ceiling never claims a precision it has not got.
    static func kfmt(_ n: Double) -> String {
        // An axis tick, so the unit changes with the magnitude: a ceiling of a million reads
        // `1M`, never `1000K` — which is two line breaks in a 26pt column.
        // The promotion is decided after rounding, not before: a figure of 999,999 scaled to
        // thousands is 999.999, which prints as `1000K`. A thousand of anything is the next
        // unit, so the boundary moves to where the rounded label would read four digits.
        if n >= 999_950 { return onePlus(n / 1_000_000) + "M" }
        return n >= 1000 ? onePlus(n / 1000) + "K" : String(Int(n.rounded()))
    }

    /// Money in a column, with `<$0.01` rather than a figure rounded to `$0.00`, which reads
    /// as free instead of as too small to show. The exact figure lives beside it in the row.
    static func usd2(_ n: Double) -> String {
        n > 0 && n < 0.01 ? "<$0.01" : String(format: "$%.2f", n)
    }

    /// A request's own money, unrounded: an invoice is read against the number it stores.
    static func usdExact(_ n: Double) -> String {
        var s = String(format: "%.6f", n)
        while s.hasSuffix("0") { s.removeLast() }
        let frac = s.split(separator: ".", omittingEmptySubsequences: false).last.map(String.init) ?? ""
        if frac.count < 2 { s += String(repeating: "0", count: 2 - frac.count) }
        return "$" + s
    }

    /// A duration as a trace writes it: `840ms`, `2.4s`.
    static func ms(_ v: Double) -> String {
        v >= 1000 ? onePlus(v / 1000) + "s" : String(Int(v.rounded())) + "ms"
    }

    /// `18:41` from minutes since midnight.
    static func clock(_ mins: Int) -> String {
        String(format: "%02d:%02d", mins / 60, mins % 60)
    }

    /// Whole percentages that add up to 100. Rounding each part on its own printed
    /// `1 + 9 + 68 + 13 + 8 = 99`, so the remainder goes to the parts that were rounded down
    /// hardest, the way an election splits seats.
    static func percents(_ values: [Double], total: Double? = nil) -> [Int] {
        let sum = total ?? values.reduce(0, +)
        guard sum > 0 else { return values.map { _ in 0 } }
        let raw = values.map { $0 / sum * 100 }
        var whole = raw.map { Int($0.rounded(.down)) }
        var left = 100 - whole.reduce(0, +)
        let order = raw.enumerated()
            .map { (i: $0.offset, rem: $0.element - $0.element.rounded(.down)) }
            .sorted { $0.rem > $1.rem }
        for part in order {
            if left <= 0 { break }
            whole[part.i] += 1
            left -= 1
        }
        return whole
    }

    /// A round ceiling for the chart's axis: `35.1K` → `40K`.
    static func niceCeil(_ n: Double) -> Double {
        let v = max(n, 1)
        let mag = pow(10, log10(v).rounded(.down))
        let norm = v / mag
        let step: Double = [1, 1.5, 2, 2.5, 3, 4, 5, 10].first { norm <= $0 } ?? 10
        return step * mag
    }
}

/// The page's calendar, in one place.
///
/// The prototype baked its mock month into three separate strings (`17-11-2026` was a literal
/// ternary next to a `Nov ${askedDay}` next to a `${label}, 2026`), which is the defect §13.8
/// of the brief names. Here there is one `Calendar` and one `now`: the card's corner, the
/// readout, the chart's axis and every row's date are all readings of the same day.
enum UsageClock {
    static func startOfDay(_ date: Date, _ calendar: Calendar) -> Date {
        calendar.startOfDay(for: date)
    }

    static func add(_ days: Int, _ date: Date, _ calendar: Calendar) -> Date {
        calendar.date(byAdding: .day, value: days, to: date) ?? date
    }

    /// Minutes since midnight, which is how a row's clock is stored: one number for the
    /// chart's bucket and the row's stamp, so the two cannot disagree about a request.
    static func minutes(_ date: Date, _ calendar: Calendar) -> Int {
        let parts = calendar.dateComponents([.hour, .minute], from: date)
        return (parts.hour ?? 0) * 60 + (parts.minute ?? 0)
    }

    /// The Monday of the week `date` is in. Weeks are Monday-first here because the range is a
    /// work week, not a calendar page: "this week" on a Monday is one day, and it says so.
    static func monday(of date: Date, _ calendar: Calendar) -> Date {
        let weekday = calendar.component(.weekday, from: date) // 1 = Sunday
        let back = (weekday - 2 + 7) % 7
        return add(-back, date, calendar)
    }

    static func monthStart(_ date: Date, _ calendar: Calendar) -> Date {
        calendar.date(from: calendar.dateComponents([.year, .month], from: date)) ?? date
    }

    static func yearStart(_ date: Date, _ calendar: Calendar) -> Date {
        calendar.date(from: calendar.dateComponents([.year], from: date)) ?? date
    }

    /// `Nov 17` — the card's corner and the readout's first half.
    static func monthDay(_ date: Date, _ calendar: Calendar) -> String {
        let f = DateFormatter()
        f.calendar = calendar
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "MMM d"
        return f.string(from: date)
    }

    /// `November 2026` — a range that is a month reads as its name, not as two of them.
    static func monthName(_ date: Date, _ calendar: Calendar) -> String {
        let f = DateFormatter()
        f.calendar = calendar
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "MMMM yyyy"
        return f.string(from: date)
    }

    /// `Nov` — a month bucket's axis label.
    static func shortMonth(_ date: Date, _ calendar: Calendar) -> String {
        let f = DateFormatter()
        f.calendar = calendar
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "MMM"
        return f.string(from: date)
    }

    static func yearLabel(_ date: Date, _ calendar: Calendar) -> String {
        let f = DateFormatter()
        f.calendar = calendar
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "yyyy"
        return f.string(from: date)
    }

    /// `17-11-2026` — the log's own column, which is a record, not a reading.
    static func stamp(_ date: Date, _ calendar: Calendar) -> String {
        let f = DateFormatter()
        f.calendar = calendar
        f.locale = Locale(identifier: "en_US_POSIX")
        f.dateFormat = "dd-MM-yyyy"
        return f.string(from: date)
    }
}

// MARK: - A request

/// One row of the log: everything the page draws comes from here, so nothing above the chart
/// can be a stored total.
struct UsageRequest: Identifiable, Hashable, Codable {
    var id: String
    /// Minutes since midnight on `day`. One source for the log's clock and the chart's bucket,
    /// so the two cannot disagree.
    var at: Int
    /// The day it happened on, at start of day.
    var day: Date
    /// The provider mark: `claude`, `openai`, `commandcode`, …
    var mark: String
    /// The connection that served it, by its own name: "Passy", "Opencode Go", "Claude
    /// Code". The mark is the vendor and two connections can share it; this is the one the
    /// row prints, because "Custom provider" on a request that went to a plan is a fact
    /// nobody can act on.
    var providerName: String?
    /// The card that paid, by id: the only thing that says who spent the money, and it is
    /// written in the span rather than guessed from a mark.
    var cardID: String?
    /// The card's name as the span wrote it. A card deleted after it spent money is gone
    /// from the list, and its requests are not unassigned: the name is still the truth.
    var cardName: String?
    var model: String
    var tin: Double
    var tout: Double
    /// Cache read and write are kept apart from `tin` because they are billed differently, so
    /// a total that folded them into the input would be wrong about money as well as shape.
    var cr: Double
    var cw: Double
    var usd: Double
    /// e.g. `429`, drawn after the flows: the request is in the log *because* it failed.
    var status: Int?

    /// Every token it moved, cache included. One helper, because a second total that forgets
    /// the cache is the easy mistake.
    var tokens: Double { tin + tout + cr + cw }
    /// What the ↑ arrow carries: the prompt side.
    var prompt: Double { tin + cr + cw }

    /// The bill split the way an invoice splits it. Passy records one total per request, so
    /// this is an allocation of that total — by tokens, output weighted at four, the ratio
    /// every model here charges. The halves always add up to `usd`; nothing is invented.
    var split: (input: Double, output: Double) {
        let input = prompt
        let output = tout * 4
        let weight = input + output
        guard weight > 0 else { return (usd, 0) }
        return (usd * input / weight, usd * output / weight)
    }
}

// MARK: - Spans

/// A span: its **own** time, excluding its children.
///
/// Restated because everything else depends on it: a parent *reads* as its whole subtree and
/// *stores* only its overhead. A port that treated the displayed value as the stored one would
/// double every request's duration.
struct UsageSpan: Identifiable {
    var id: String
    var label: String
    var ms: Double
    var colour: Color
    var children: [UsageSpan] = []

    /// What a span is worth on screen: itself plus everything under it.
    var total: Double {
        ms + children.reduce(0) { $0 + $1.total }
    }

    /// The leaves, in order, for the bar.
    ///
    /// A bar of parents and children drawn end to end would count the same milliseconds twice.
    /// A parent **with** children still contributes a leaf of its own when `ms > 0`, placed
    /// before its first child, which is how the queue wait and the formatting become visible
    /// rather than implied. A parent with `ms == 0` contributes nothing — it is a container.
    var leaves: [UsageSpan] {
        if children.isEmpty { return [self] }
        var out: [UsageSpan] = []
        if ms > 0 { out.append(UsageSpan(id: id, label: label, ms: ms, colour: colour)) }
        for child in children { out.append(contentsOf: child.leaves) }
        return out
    }
}

/// The trace palette: one indigo ramp, dark at the root and lighter toward the leaves.
///
/// Not the page's blue/teal/violet/red: a span that reused those read as another chart entry,
/// and the strip under a row would look like a second copy of the histogram above it.
enum UsageSpanHue {
    static let root = Color(hex: 0x2B2585)
    static let step = Color(hex: 0x4B45C9)
    static let model = Color(hex: 0x7F7BEE)
    static let tool = Color(hex: 0xB6B3FA)
}

extension UsageRequest {
    /// The request's span timeline, derived from its own numbers.
    ///
    /// Derived rather than listed per row: a longer prompt takes longer to assemble, a longer
    /// answer streams for longer. When the gateway records real OTel spans this is the one
    /// function that changes, and everything downstream — the leaves, the bar, the tree, the
    /// tooltip — is already generic.
    var spans: UsageSpan {
        let queue = (30 + tokens / 900).rounded()
        let classify = (120 + tin / 60).rounded()
        let model = (420 + tout * 1.4 + (cr > 0 ? 0 : 380)).rounded()
        let retrieve = cr > 0 ? (90 + cr / 40).rounded() : 0
        let ragModel = cr > 0 ? (180 + cr / 60).rounded() : 0
        let format = (80 + tout * 0.35).rounded()
        let stream = (40 + tout * 0.25).rounded()

        var steps: [UsageSpan] = [
            UsageSpan(
                id: "classify",
                label: "classify_query",
                ms: classify,
                colour: UsageSpanHue.step,
                children: [
                    UsageSpan(id: "classify-model", label: "chat_completion_create", ms: model, colour: UsageSpanHue.model),
                ]
            ),
        ]
        // A cache read is the only thing in this data that says a tool ran. In the real app
        // the spans come from OTel; the inference is the mock's, not the page's.
        if cr > 0 {
            steps.append(
                UsageSpan(
                    id: "tool",
                    label: "contact_insight_tool",
                    ms: 0,
                    colour: UsageSpanHue.tool,
                    children: [
                        UsageSpan(
                            id: "retrieve",
                            label: "retrieve_documents_rag",
                            ms: retrieve,
                            colour: UsageSpanHue.step,
                            children: [
                                UsageSpan(id: "rag-model", label: "chat_completion_create", ms: ragModel, colour: UsageSpanHue.model),
                            ]
                        ),
                    ]
                )
            )
        }
        steps.append(
            UsageSpan(
                id: "format",
                label: "format_response",
                ms: format,
                colour: UsageSpanHue.step,
                children: [
                    UsageSpan(id: "stream", label: "stream_response", ms: stream, colour: UsageSpanHue.model),
                ]
            )
        )
        return UsageSpan(id: "root", label: "handle_query", ms: queue, colour: UsageSpanHue.root, children: steps)
    }
}

// MARK: - Token kinds

/// One of the four things a strip can be made of. One list feeds the strip, its card and its
/// accessible name, so they cannot disagree.
struct UsageKind: Identifiable {
    var id: String
    var label: String
    var value: Double
    var colour: Color
}

enum UsageTokenHue {
    /// Input and output are the reference's blue and red; the cache pair are its neighbours on
    /// the wheel, so a strip reads as prompt (blue, teal, violet) then completion (red) — without
    /// a legend. Deliberately not theme tokens: the job is telling four slivers apart at 3pt.
    static let input = Color(hex: 0x2F6FED)
    static let cacheRead = Color(hex: 0x12A594)
    static let cacheWrite = Color(hex: 0x8B5CF6)
    static let output = Color(hex: 0xE5484D)
}

// MARK: - Ranges

enum UsageRange: String, CaseIterable, Identifiable {
    case today = "Today"
    case yesterday = "Yesterday"
    case thisWeek = "This week"
    case lastWeek = "Last week"
    case thisMonth = "This month"
    case lastMonth = "Last month"
    case thisYear = "This year"
    case lastYear = "Last year"
    case allTime = "All time"

    var id: String { rawValue }

    /// The range the page opens at.
    ///
    /// Kept across launches because the window is a decision about what you are reading, not
    /// a fact about the machine: a panel that forgets it answers "today" every morning, and
    /// reading a week's spend meant picking the week again on every open.
    static let storedKey = "passy.usage.range"
    /// The ring on the Utility page has a window of its own: it answers "where did the spend
    /// go", and a person can want that for today while reading requests for the month.
    static let utilityKey = "passy.utility.range"

    static func stored(_ key: String = storedKey) -> UsageRange? {
        UserDefaults.standard.string(forKey: key).flatMap(UsageRange.init(rawValue:))
    }

    func remember(_ key: String = storedKey) {
        UserDefaults.standard.set(rawValue, forKey: key)
    }

    /// The chip that keeps every day there is.
    ///
    /// Named rather than compared, because "everything" is not a date arithmetic answer: the
    /// ring asks the gateway for all of it once, and the only chip that can take those figures
    /// whole is this one.
    var coversEverything: Bool { self == .allTime }

    /// The word the log's empty state uses: "No requests last month."
    var word: String {
        switch self {
        case .today: "today"
        case .yesterday: "yesterday"
        case .thisWeek: "this week"
        case .lastWeek: "last week"
        case .thisMonth: "this month"
        case .lastMonth: "last month"
        case .thisYear: "this year"
        case .lastYear: "last year"
        case .allTime: "all time"
        }
    }

    /// How the chart buckets the range. A day is hours; a week or a month is days; a year is
    /// months, because 365 daily buckets three pixels wide is a hairball rather than a chart.
    enum Span { case hour, day, month }

    var span: Span {
        switch self {
        case .today, .yesterday: .hour
        case .thisWeek, .lastWeek, .thisMonth, .lastMonth: .day
        case .thisYear, .lastYear, .allTime: .month
        }
    }

    /// The days the range covers, oldest first; `nil` means every row there is.
    func days(now: Date, calendar: Calendar) -> [Date]? {
        let today = UsageClock.startOfDay(now, calendar)
        let add = { (n: Int, d: Date) in UsageClock.add(n, d, calendar) }
        let monday = UsageClock.monday(of: today, calendar)
        let monthStart = UsageClock.monthStart(today, calendar)
        let yearStart = UsageClock.yearStart(today, calendar)

        switch self {
        case .today:
            return [today]
        case .yesterday:
            return [add(-1, today)]
        case .thisWeek:
            return UsageRange.step(from: monday, to: today, add: add)
        case .lastWeek:
            let start = add(-7, monday)
            return UsageRange.step(from: start, to: add(6, start), add: add)
        case .thisMonth:
            return UsageRange.step(from: monthStart, to: today, add: add)
        case .lastMonth:
            let end = add(-1, monthStart)
            return UsageRange.step(from: UsageClock.monthStart(end, calendar), to: end, add: add)
        case .thisYear:
            return UsageRange.step(from: yearStart, to: today, add: add)
        case .lastYear:
            let end = add(-1, yearStart)
            return UsageRange.step(from: UsageClock.yearStart(end, calendar), to: end, add: add)
        case .allTime:
            return nil
        }
    }

    /// The card's own corner: the question as it was asked.
    func dates(rows: [UsageRequest], now: Date, calendar: Calendar) -> String {
        if let first = rows.map(\.day).min(), let last = rows.map(\.day).max() {
            switch self {
            case .today, .yesterday:
                return UsageClock.monthDay(first, calendar)
            case .thisWeek, .lastWeek, .allTime:
                return first == last
                    ? UsageClock.monthDay(first, calendar)
                    : "\(UsageClock.monthDay(first, calendar)) to \(UsageClock.monthDay(last, calendar))"
            case .thisMonth:
                return UsageClock.monthName(first, calendar)
            case .lastMonth:
                return UsageClock.monthName(first, calendar)
            case .thisYear, .lastYear:
                return UsageClock.yearLabel(first, calendar)
            }
        }
        let today = UsageClock.startOfDay(now, calendar)
        switch self {
        case .today: return UsageClock.monthDay(today, calendar)
        case .yesterday: return UsageClock.monthDay(UsageClock.add(-1, today, calendar), calendar)
        case .thisWeek: return UsageClock.monthDay(UsageClock.monday(of: today, calendar), calendar)
            + " to " + UsageClock.monthDay(today, calendar)
        case .lastWeek:
            let start = UsageClock.add(-7, UsageClock.monday(of: today, calendar), calendar)
            return UsageClock.monthDay(start, calendar) + " to " + UsageClock.monthDay(UsageClock.add(6, start, calendar), calendar)
        case .thisMonth: return UsageClock.monthName(today, calendar)
        case .lastMonth: return UsageClock.monthName(UsageClock.add(-1, UsageClock.monthStart(today, calendar), calendar), calendar)
        case .thisYear: return UsageClock.yearLabel(today, calendar)
        case .lastYear: return UsageClock.yearLabel(UsageClock.add(-1, UsageClock.yearStart(today, calendar), calendar), calendar)
        case .allTime: return "All time"
        }
    }

    private static func step(from: Date, to: Date, add: (Int, Date) -> Date) -> [Date] {
        var out: [Date] = []
        var day = from
        var guardCount = 0
        while day <= to && guardCount < 400 {
            out.append(day)
            day = add(1, day)
            guardCount += 1
        }
        return out
    }
}

// MARK: - What a typed search means

/// A search that reads dates as well as text.
///
/// The chips answer "which card, which model"; the one question a chip asks badly is "when",
/// because a range is a list of presets and the answer is usually a time you have in mind —
/// "from lunch", "before standup". So the field takes dates the way a calendar takes them,
/// and everything that is not a date stays as text: `from 14:00 codex` works, with no mode
/// to switch.
///
/// The vocabulary is four shapes, each closed by the words around it:
/// `after 14:00` / `before 16:00` (one end), `between 9 and 11` (both ends, as two clocks or
/// two days), `since yesterday` (a day with an open end), `yesterday` (one day), plus the
/// hyphenated `9-11am`. A `between` that is neither two clocks nor two days stays text
/// rather than answering half of it.
struct UsageQuery: Equatable {
    var from: Int?
    var to: Int?
    /// The word as typed, so the reading repeats the question rather than a translation of it:
    /// "after 20:00" is not silently "from 20:00".
    var fromWord: String?
    var toWord: String?
    /// `before` excludes the minute it names; `to` includes it.
    var strictTo = false
    /// The days named, as offsets from today: `today` = 0, `yesterday` = -1. Both ends are kept
    /// so `between yesterday and today` is one answer rather than the last word winning, and
    /// `since yesterday` is `dayFrom` with no upper end (today).
    var dayFrom: Int?
    var dayTo: Int?
    /// A single named day, when the words name exactly one.
    var day: Int? { dayFrom != nil && dayFrom == dayTo ? dayFrom : nil }
    var text = ""

    var windowed: Bool { from != nil || to != nil }
    /// The search names a day, a day range, or everything since a day.
    var dayWindowed: Bool { dayFrom != nil }

    /// `9`, `9:30`, `9am`, `16:00`, `4:30pm` → minutes since midnight, or nil.
    static func clock(_ raw: String) -> Int? {
        var s = raw.trimmingCharacters(in: .whitespaces).lowercased()
        guard !s.isEmpty else { return nil }
        var meridiem: String?
        for suffix in ["am", "pm"] where s.hasSuffix(suffix) {
            meridiem = suffix
            s.removeLast(2)
        }
        let parts = s.split(separator: ":", omittingEmptySubsequences: false)
        guard (1...2).contains(parts.count), let h = Int(parts[0]), parts[0].count <= 2 else { return nil }
        var minutes = 0
        if parts.count == 2 {
            guard parts[1].count == 2, let m = Int(parts[1]), (0...59).contains(m) else { return nil }
            minutes = m
        }
        var hour = h
        if let meridiem {
            guard (1...12).contains(h) else { return nil }
            hour = h % 12 + (meridiem == "pm" ? 12 : 0)
        } else {
            guard (0...23).contains(h) else { return nil }
        }
        return hour * 60 + minutes
    }

    static func parse(_ raw: String) -> UsageQuery {
        var out = UsageQuery()
        let words = raw.split(whereSeparator: { $0 == " " || $0 == "\t" }).map(String.init)
        var text: [String] = []
        var i = 0

        while i < words.count {
            let word = words[i].lowercased()

            // `between A and B`, for two clocks or two days. The word is the one command that
            // cannot be read one token at a time — the `and` is what makes it a pair — so it is
            // matched before the single-ended forms that would otherwise claim `between`'s
            // operands as loose text.
            if word == "between", i + 3 < words.count, words[i + 2].lowercased() == "and" {
                let a = words[i + 1].lowercased(), b = words[i + 3].lowercased()
                if let start = clock(a), let end = clock(b) {
                    out.from = start
                    out.to = end
                    out.fromWord = "between"
                    out.toWord = "and"
                    i += 4
                    continue
                }
                if let start = dayIndex(a), let end = dayIndex(b) {
                    out.dayFrom = start
                    out.dayTo = end
                    i += 4
                    continue
                }
                // `between yesterday and 11:00` is not two clocks and not two days, so it is
                // what it looks like: four words of search text. Half-reading it would answer a
                // question nobody asked.
                text.append(contentsOf: words[i..<min(i + 4, words.count)])
                i += 4
                continue
            }
            if ["from", "since", "after"].contains(word), i + 1 < words.count, let t = clock(words[i + 1]) {
                out.from = t
                out.fromWord = word
                i += 2
                continue
            }
            // A day on either side of the window: `since yesterday` keeps today as the open
            // end, `until yesterday` keeps everything up to it.
            if ["from", "since", "after"].contains(word), i + 1 < words.count,
               let d = dayIndex(words[i + 1].lowercased()) {
                out.dayFrom = d
                i += 2
                continue
            }
            // `9 to 11` — a range whose start has no word in front of it. Only when nothing
            // else named a start, so `from 9 to 11` keeps its own reading.
            if ["to", "until"].contains(word), out.from == nil, i + 1 < words.count,
               let end = clock(words[i + 1]), i > 0, let start = clock(words[i - 1]) {
                if text.last == words[i - 1] { text.removeLast() }
                out.from = start
                out.to = end
                out.fromWord = nil
                out.toWord = word
                i += 2
                continue
            }
            if ["to", "until", "before"].contains(word), i + 1 < words.count, let t = clock(words[i + 1]) {
                out.to = t
                out.toWord = word
                out.strictTo = word == "before"
                i += 2
                continue
            }
            if ["to", "until", "before"].contains(word), i + 1 < words.count,
               let d = dayIndex(words[i + 1].lowercased()) {
                out.dayTo = d
                i += 2
                continue
            }
            if ["on", "day", "date"].contains(word), i + 1 < words.count,
               let d = dayIndex(words[i + 1].lowercased()) {
                out.dayFrom = d
                out.dayTo = d
                i += 2
                continue
            }
            if let d = dayIndex(word) {
                out.dayFrom = d
                out.dayTo = d
                i += 1
                continue
            }
            // One token, both ends: `14:00-16:00`, `9-11am`.
            let halves = word.split(separator: "-").count == 2
                ? word.split(separator: "-").map(String.init)
                : word.split(separator: "–").map(String.init)
            if halves.count == 2, let a = clock(halves[0]), let b = clock(halves[1]) {
                out.from = a
                out.to = b
                i += 1
                continue
            }
            text.append(words[i])
            i += 1
        }

        out.text = text.joined(separator: " ").lowercased()
        return out
    }

    /// 0 = today, -1 = yesterday.
    private static func dayIndex(_ word: String) -> Int? {
        switch word {
        case "today": 0
        case "yesterday": -1
        default: nil
        }
    }

    /// The named days as a sentence, for the lines that say which day they are counting:
    /// `today`, `yesterday`, `yesterday–today`.
    var dayPhrase: String? {
        func name(_ offset: Int) -> String { offset == 0 ? "today" : "yesterday" }
        guard let from = dayFrom else { return nil }
        guard let to = dayTo else { return "since \(name(from))" }
        return from == to ? name(from) : "\(name(min(from, to))) to \(name(max(from, to)))"
    }

    /// The window as a sentence, for the readout under the field: `Nov 17, before 16:00`.
    func windowDescription(_ dayLabel: String) -> String {
        if let from, let to {
            if let fromWord, let toWord {
                return "\(dayLabel), \(fromWord) \(UsageFormat.clock(from)) \(toWord) \(UsageFormat.clock(to))"
            }
            return "\(dayLabel), \(UsageFormat.clock(from)) to \(UsageFormat.clock(to))"
        }
        if let from {
            return "\(dayLabel), \(fromWord ?? "from") \(UsageFormat.clock(from))"
        }
        if let to {
            return "\(dayLabel), \(toWord ?? "to") \(UsageFormat.clock(to))"
        }
        return dayLabel
    }
}

// MARK: - Chart buckets

struct UsageSlice: Identifiable, Hashable {
    var model: String
    var value: Double
    var usd: Double
    var id: String { model }
}

struct UsageBucket: Identifiable, Hashable {
    /// The axis label and the pill's tail: `08:00`, `Nov 1`, `Mar`.
    var label: String
    /// The pill's head: `Nov 17, 08:00`, `Nov 1, 2026`, `March 2026`.
    var stamp: String
    var slices: [UsageSlice]
    var total: Double
    var spent: Double
    var id: String { stamp }
}

// MARK: - Cards and trace endpoints

/// The card a request was billed to. A card is the routing entry; the request carries only its
/// mark, so two cards routing the same provider cannot be told apart — the same root cause the
/// other pages' briefs name, and the reason this list is one provider per card here.
struct UsageCard: Identifiable, Hashable {
    var id: String
    var name: String
    var marks: [String]
    var traceIDs: [String]

    /// The same pair the Cards page seeds, with the same collector on Production. When both
    /// pages read the gateway this list stops being a constant; the call site does not move.
    static var seed: [UsageCard] {
        guard Sample.enabled else { return [] }
        return [
            UsageCard(id: "c1", name: "Production", marks: ["claude", "openrouter"], traceIDs: ["t2"]),
            UsageCard(id: "c2", name: "Staging", marks: ["openrouter"], traceIDs: []),
        ]
    }
}

struct UsageEndpoint: Identifiable, Hashable {
    var id: String
    var name: String
    var url: String

    static var seed: [UsageEndpoint] {
        guard Sample.enabled else { return [] }
        return [UsageEndpoint(id: "t2", name: "Laminar", url: "https://api.example.com")]
    }

    /// A remote endpoint a browser can be pointed at. A local collector has nothing a browser
    /// can reach, so its rows copy the bare id instead of inventing a link.
    var isReachable: Bool {
        let u = url.trimmingCharacters(in: .whitespaces)
        guard u.hasPrefix("http://") || u.hasPrefix("https://") else { return false }
        return !["http://localhost", "https://localhost", "http://127.0.0.1", "https://127.0.0.1",
                "http://[::1]", "https://[::1]"].contains(where: { u.hasPrefix($0) })
    }

    /// The endpoint's base with `/traces/<id>` on the end. A collector's OTLP path is not part
    /// of the browser link, so it is stripped before the id is appended.
    func link(for request: String) -> String? {
        guard isReachable else { return nil }
        var base = url.trimmingCharacters(in: .whitespaces)
        while base.hasSuffix("/") { base.removeLast() }
        for suffix in ["/v1/traces", "/traces"] where base.hasSuffix(suffix) {
            base.removeLast(suffix.count)
        }
        return base.isEmpty ? nil : "\(base)/traces/\(request)"
    }
}

// MARK: - Colours

enum UsagePalette {
    /// A model's colour. One definition, in `UFmt`, because this was the second copy of it.
    ///
    /// The two copies disagreed: this one hashed the name and never consulted the named table
    /// below it, while the limits page consulted the table and fell back to the model's
    /// position in a list. Neither was the same answer as the other, so one model drew as
    /// violet in the limits ring and as pink in a usage bar, and five models squeezed into
    /// three visible colours. The named table went with the second copy.
    static func model(_ name: String, all: [String]) -> Color {
        UFmt.modelColour(name, all)
    }

    /// Provider names as people read them, for the facet and the account line.
    static func providerName(_ mark: String) -> String {
        switch mark {
        case "claude": "Claude"
        case "openai": "OpenAI"
        case "anthropic": "Anthropic"
        case "githubcopilot", "copilot": "GitHub Copilot"
        case "cursor": "Cursor"
        case "opencode": "OpenCode"
        case "openrouter": "OpenRouter"
        case "xai": "xAI"
        case "mistral": "Mistral"
        case "deepseek": "DeepSeek"
        case "perplexity": "Perplexity"
        case "minimax": "MiniMax"
        case "commandcode": "Command Code"
        case "custom": "Custom provider"
        case "gemini": "Gemini"
        case "groq": "Groq"
        case "kimi": "Kimi"
        case "qwen": "Qwen"
        case "zhipu": "Z.ai"
        case "meta": "Meta"
        case "nvidia": "NVIDIA"
        case "amazon": "Amazon"
        case "alibaba": "Alibaba"
        case "bytedance": "ByteDance"
        case "google": "Google"
        case "cohere": "Cohere"
        case "microsoft": "Microsoft"
        case "openclaw": "OpenClaw"
        case "warp": "Warp"
        case "windsurf": "Windsurf"
        case "cline": "Cline"
        case "trae": "Trae"
        case "antigravity": "Antigravity"
        case "hermes": "Hermes"
        default: mark.prefix(1).uppercased() + mark.dropFirst()
        }
    }

}

// MARK: - The page's model

@Observable
final class UsageModel {
    // What the page is showing.
    var query = ""
    /// A change is a choice, so it is written. The value a capture passes is not a choice:
    /// it goes into `rangeValue` directly, because an observer on this property cannot tell
    /// the two apart and a screenshot ended up rewriting what the app opens at.
    var range: UsageRange {
        get { rangeValue }
        set {
            rangeValue = newValue
            newValue.remember()
        }
    }
    private var rangeValue: UsageRange
    var selectedCards: Set<String> = []
    var selectedProviders: Set<String> = []
    var selectedModels: Set<String> = []

    /// One request open at a time: the log stays scannable and the detail is a click.
    var openRow: String?
    /// `id` / `link`, with the request it belongs to, so each tick is its own.
    var copied: String?
    /// The bucket under the pointer, if any.
    var hoveredBucket: Int?
    /// The column and its card are two targets with one bucket. They are kept apart because
    /// moving from the column onto the card can deliver the card's enter *before* the
    /// column's exit: with one counter, that later exit scheduled a close the card could not
    /// cancel, so the card slipped away after the delay while the pointer was still on it,
    /// and the strip behind it opened its own card. Each target now owns its own hold; the
    /// bucket stays up while either one has the pointer.
    private var columnBucket: Int?
    private var cardBucket: Int?
    /// Bumped when a target's own hold changes, so a scheduled release from that target can
    /// tell whether the pointer came back before it fired.
    private var columnToken = 0
    private var cardToken = 0
    /// One hover card at a time on this page too: a card that is still closing owns the
    /// pointer, so the strip or trace behind it cannot open another card underneath.
    @ObservationIgnored private let popupGate = PopupGate()

    func requestPopup(_ id: String, _ inside: Bool) {
        popupGate.request(id, inside)
        applyPopup()
    }

    func requestStrip(_ inside: Bool) {
        requestPopup("strip", inside)
    }

    func requestTrace(_ id: String, _ inside: Bool) {
        requestPopup("trace:\(id)", inside)
    }

    private func applyPopup() {
        let active = popupGate.active
        if let active, active.hasPrefix("bucket:") {
            hoveredBucket = Int(active.dropFirst("bucket:".count))
            hoveredStrip = false
            hoveredTrace = nil
        } else if active == "strip" {
            hoveredBucket = nil
            hoveredStrip = true
            hoveredTrace = nil
        } else if let active, active.hasPrefix("trace:") {
            hoveredBucket = nil
            hoveredStrip = false
            hoveredTrace = String(active.dropFirst("trace:".count))
        } else {
            hoveredBucket = nil
            hoveredStrip = false
            hoveredTrace = nil
        }
    }

    /// Keeps a bucket's card open while the pointer is in its column.
    ///
    /// The card hangs above the plot with a gap between, and it is the thing the pointer has
    /// to cross to reach it. Clearing the state on the first `false` closed the card in that
    /// gap, so the rows it lists could not be read and its list could not be scrolled: it
    /// vanished while the pointer was still on its way into it.
    func holdBucket(_ index: Int) {
        columnToken += 1
        let oldColumn = columnBucket
        let oldCard = cardBucket
        columnBucket = index
        // A different column means the old card is no longer on screen; its exit cannot be
        // relied on to arrive, so its hold ends here instead of lingering.
        if cardBucket != index { cardBucket = nil }
        // The new request goes in before the old one is withdrawn, so the gate hands the card
        // to this column, not to an older popup that happens to still be inside its exit grace.
        requestPopup("bucket:\(index)", true)
        if let oldCard, oldCard != index, cardBucket != oldCard {
            requestPopup("bucket:\(oldCard)", false)
        }
        if let oldColumn, oldColumn != index, columnBucket != oldColumn, cardBucket != oldColumn {
            requestPopup("bucket:\(oldColumn)", false)
        }
    }

    /// Releases the column's hold once the pointer has been away from it for a moment.
    /// The card's own hold keeps the bucket up if the pointer has already reached the card.
    func releaseBucket(_ index: Int, after delay: TimeInterval = 0.4) {
        columnToken += 1
        let token = columnToken
        DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak self] in
            guard let self, self.columnToken == token, self.columnBucket == index else { return }
            self.columnBucket = nil
            self.settleBucket(index)
        }
    }

    /// Keeps a bucket's card open while the pointer is on the card itself.
    func holdCard(_ index: Int) {
        cardToken += 1
        let oldCard = cardBucket
        cardBucket = index
        requestPopup("bucket:\(index)", true)
        if let oldCard, oldCard != index, cardBucket != oldCard, columnBucket != oldCard {
            requestPopup("bucket:\(oldCard)", false)
        }
    }

    /// Releases the card's own hold. The column's hold takes over when the pointer went back
    /// to the bar instead of out of the card.
    func releaseCard(_ index: Int, after delay: TimeInterval = 0.4) {
        cardToken += 1
        let token = cardToken
        DispatchQueue.main.asyncAfter(deadline: .now() + delay) { [weak self] in
            guard let self, self.cardToken == token, self.cardBucket == index else { return }
            self.cardBucket = nil
            self.settleBucket(index)
        }
    }

    /// Closes the bucket only when neither the column nor the card still holds it. A newer
    /// column has already replaced the request, so a stale release cannot close it.
    private func settleBucket(_ index: Int) {
        guard columnBucket != index, cardBucket != index else { return }
        requestPopup("bucket:\(index)", false)
    }
    /// The summary strip.
    var hoveredStrip = false
    /// A row's trace bar, by request id.
    var hoveredTrace: String?

    /// Where the rows come from. A closure rather than a list, because the ledger arrives
    /// after this model is built: a `let` would keep the empty first frame forever, and the
    /// page would show a day with no requests on a gateway that had answered with forty.
    var requestsProvider: (() -> [UsageRequest])?

    private let fixedRequests: [UsageRequest]

    var requests: [UsageRequest] { requestsProvider?() ?? fixedRequests }

    let cards: [UsageCard]
    let endpoints: [UsageEndpoint]
    /// The providers this gateway has a connection for, by the name the facet reads. A
    /// provider added a minute ago has no traffic yet, and a filter that only knows what it
    /// has already seen hid it until its first request: the page was answering "what have
    /// you used" when the question was "what can I filter by".
    let connectedProviders: [String]
    let now: Date
    let calendar: Calendar

    init(
        query: String = "",
        /// Nil means nobody asked for one: the page opens at the range it was left at.
        range: UsageRange? = nil,
        open: String? = nil,
        tip: String? = nil,
        card: String? = nil,
        model: String? = nil,
        requests: [UsageRequest] = UsageRequest.seed,
        cards: [UsageCard] = UsageCard.seed,
        endpoints: [UsageEndpoint] = UsageEndpoint.seed,
        connectedProviders: [String] = [],
        now: Date = Date(),
        calendar: Calendar = .current
    ) {
        self.query = query
        self.rangeValue = range ?? UsageRange.stored() ?? .today
        self.fixedRequests = requests
        self.cards = cards
        self.endpoints = endpoints
        self.connectedProviders = connectedProviders
        self.now = now
        self.calendar = calendar
        if let card { self.selectedCards = [card] }
        if let model { self.selectedModels = [model] }
        if let open { self.openRow = open }
        self.applyTip(tip)
        popupGate.onChange = { [weak self] in
            self?.applyPopup()
        }
    }

    /// The states a pointer creates, which no capture can click. Kept here rather than in the
    /// view so `--usage-tip` and a real hover go through the same fields.
    private func applyTip(_ tip: String?) {
        guard let tip else { return }
        let parts = tip.split(separator: ":").map(String.init)
        switch parts.first {
        case "strip":
            hoveredStrip = true
        case "bucket":
            hoveredBucket = Int(parts.dropFirst().joined(separator: ":"))
        default:
            guard parts.count >= 2 else { return }
            if parts.last == "trace" { hoveredTrace = parts[0] }
        }
    }

    // MARK: Reading the field

    var parsed: UsageQuery { UsageQuery.parse(query) }

    /// A typed day outranks the range chip: "yesterday" is a date, not a preset, and asking for
    /// it under a chip that says Today should show yesterday. A `between` of two days answers
    /// with both, oldest first, and an open end (`since yesterday`) runs up to today.
    var askedDays: [Date] {
        guard let offset = parsed.dayFrom else { return [] }
        let end = parsed.dayTo ?? 0
        let start = min(offset, end), last = max(offset, end)
        let today = UsageClock.startOfDay(now, calendar)
        return (start...last).map { UsageClock.add($0, today, calendar) }
    }

    /// The one day a single named day asks for, for the sentences that need a date rather than
    /// a span.
    var askedDay: Date? { askedDays.count == 1 ? askedDays.first : nil }

    var dayLabel: String {
        let asked = askedDays
        if asked.count == 1, let one = asked.first { return UsageClock.monthDay(one, calendar) }
        if let first = asked.first, let last = asked.last {
            // `Nov 20 to 21`, not `Nov 20 to Nov 21`: the month is shared or it is not, and
            // repeating it in a line that has ten points of type is the difference between a
            // date and a diagram.
            let head = UsageClock.monthDay(first, calendar)
            let tail = UsageClock.monthDay(last, calendar)
            if head.split(separator: " ").first == tail.split(separator: " ").first,
               let short = tail.split(separator: " ").last {
                return "\(head) to \(short)"
            }
            return "\(head) to \(tail)"
        }
        return range.dates(rows: inRange, now: now, calendar: calendar)
    }

    /// The range chip's word. A preset is only the range when the field is not carrying a
    /// day or a window of its own: those are a second way to say when, and when they are in
    /// the field the chip stops claiming Today and says Custom.
    var rangeTitle: String {
        parsed.windowed || parsed.dayWindowed ? "Custom" : range.rawValue
    }

    // MARK: Filtering

    /// The rows the range alone allows. Every number above the chart is a reduction over what
    /// survives *all* the filters, so this is only the first step.
    var inRange: [UsageRequest] {
        let asked = askedDays
        if !asked.isEmpty {
            return requests.filter { row in asked.contains { calendar.isDate($0, inSameDayAs: row.day) } }
        }
        guard let days = range.days(now: now, calendar: calendar) else { return requests }
        let set = Set(days)
        return requests.filter { set.contains($0.day) }
    }

    private func inWindow(_ r: UsageRequest, _ typed: UsageQuery) -> Bool {
        if let from = typed.from, r.at < from { return false }
        if let to = typed.to {
            if typed.strictTo ? r.at >= to : r.at > to { return false }
        }
        return true
    }

    /// The card a request was routed through, or nil when none was.
    ///
    /// A request made with the gateway's own key never passed a card, and printing
    /// "Unassigned" on it named an absence as if it were a bucket someone chose. The row
    /// now says nothing in that slot; the filter still has its own entry for the bucket.
    func cardName(of r: UsageRequest) -> String? {
        if let id = r.cardID, let card = cards.first(where: { $0.id == id }) {
            return card.name
        }
        if let name = r.cardName, !name.isEmpty { return name }
        return cards.first { $0.marks.contains(r.mark) }?.name
    }

    func endpoint(for r: UsageRequest) -> UsageEndpoint? {
        let own = (cards.first { $0.marks.contains(r.mark) }?.traceIDs ?? [])
            .compactMap { id in endpoints.first { $0.id == id } }
        return own.first { $0.isReachable } ?? endpoints.first { $0.isReachable }
    }

    /// A value the page derives from its rows, kept until the rows or the controls change.
    ///
    /// `body` runs on every hover, every keystroke and every poll, and this page derived its
    /// chart, its totals, its tiles and its list separately inside it: a dozen full passes
    /// over hundreds of rows per render, each building a lowercased string per row. That is
    /// where opening the page was spending its time.
    private final class RenderMemo<Key: Hashable, Value> {
        private var key: Key?
        private var stored: Value?

        func read(_ key: Key, _ build: () -> Value) -> Value {
            if let key0 = self.key, key0 == key, let stored { return stored }
            let built = build()
            self.key = key
            self.stored = built
            return built
        }
    }

    /// What the filtered log depends on. The stamp is the incoming rows, so a poll that brings
    /// a new request invalidates without the page having to know a poll happened.
    private struct RowsKey: Hashable {
        var stamp: Int
        var range: UsageRange
        var askedDays: [Date]
        var text: String
        var from: Int
        var to: Int
        var strictTo: Bool
        var cards: Set<String>
        var providers: Set<String>
        var models: Set<String>
    }

    /// Cheap signature of the rows this page was handed: a change of count, of the newest or
    /// oldest request, or of the money they carry is a change of what the page draws.
    private var rowsStamp: Int {
        var hasher = Hasher()
        let incoming = requests
        hasher.combine(incoming.count)
        hasher.combine(incoming.first?.id)
        hasher.combine(incoming.last?.id)
        var usd = 0.0
        for row in incoming { usd += row.usd }
        hasher.combine(usd)
        return hasher.finalize()
    }

    private let rowsMemo = RenderMemo<RowsKey, [UsageRequest]>()

    /// The log, narrowed by every chip and by what was typed.
    var rows: [UsageRequest] {
        let typed = parsed
        let key = RowsKey(
            stamp: rowsStamp,
            range: range,
            askedDays: askedDays,
            text: typed.text,
            from: typed.from ?? 0,
            to: typed.to ?? 0,
            strictTo: typed.strictTo,
            cards: selectedCards,
            providers: selectedProviders,
            models: selectedModels
        )
        return rowsMemo.read(key) { rowsUncached(typed) }
    }

    private func rowsUncached(_ typed: UsageQuery) -> [UsageRequest] {
        let q = typed.text
        return inRange.filter { r in
            // The chip list still offers the bucket for a request with no card, so the filter
            // matches on the same word the menu shows even though the row no longer prints it.
            (selectedCards.isEmpty
                || selectedCards.contains(cardName(of: r) ?? "Unassigned"))
                && (selectedProviders.isEmpty || selectedProviders.contains(UsagePalette.providerName(r.mark)))
                && (selectedModels.isEmpty || selectedModels.contains(r.model))
                && inWindow(r, typed)
                && (q.isEmpty || "\(r.id) \(r.model)".lowercased().contains(q))
        }
    }

    /// The log, newest first: today before yesterday, then by the clock.
    /// Said under the log when the window holds more rows than one read returns.
    ///
    /// `nil` in the ordinary case, so nothing is drawn: a page that always explains itself is
    /// a page with a permanent disclaimer under it.
    var pageNote: String?

    var sortedRows: [UsageRequest] {
        rows.sorted { a, b in
            if a.day != b.day { return a.day > b.day }
            return a.at > b.at
        }
    }

    var rangeEmpty: Bool { inRange.isEmpty }

    // MARK: The four tiles, reduced from the rows

    var inputTotal: Double { rows.reduce(0) { $0 + $1.tin } }
    var outputTotal: Double { rows.reduce(0) { $0 + $1.tout } }
    var cacheReadTotal: Double { rows.reduce(0) { $0 + $1.cr } }
    var cacheWriteTotal: Double { rows.reduce(0) { $0 + $1.cw } }
    var tokenTotal: Double { rows.reduce(0) { $0 + $1.tokens } }
    var spendTotal: Double { rows.reduce(0) { $0 + $1.usd } }

    var tiles: [(label: String, value: String)] {
        [
            ("Spend", UsageFormat.usd2(spendTotal)),
            ("Input", UsageFormat.compact(inputTotal)),
            ("Output", UsageFormat.compact(outputTotal)),
            ("Requests", String(rows.count)),
        ]
    }

    /// Prompt side first, then the cache it read and wrote, then what the model wrote.
    var kinds: [UsageKind] {
        [
            UsageKind(id: "input", label: "Input", value: inputTotal, colour: UsageTokenHue.input),
            UsageKind(id: "cacheRead", label: "Cache read", value: cacheReadTotal, colour: UsageTokenHue.cacheRead),
            UsageKind(id: "cacheWrite", label: "Cache write", value: cacheWriteTotal, colour: UsageTokenHue.cacheWrite),
            UsageKind(id: "output", label: "Output", value: outputTotal, colour: UsageTokenHue.output),
        ]
    }

    func kinds(of r: UsageRequest) -> [UsageKind] {
        [
            UsageKind(id: "input", label: "Input", value: r.tin, colour: UsageTokenHue.input),
            UsageKind(id: "cacheRead", label: "Cache read", value: r.cr, colour: UsageTokenHue.cacheRead),
            UsageKind(id: "cacheWrite", label: "Cache write", value: r.cw, colour: UsageTokenHue.cacheWrite),
            UsageKind(id: "output", label: "Output", value: r.tout, colour: UsageTokenHue.output),
        ]
    }

    // MARK: Facets

    var cardOptions: [String] { cards.map(\.name) + ["Unassigned"] }
    var providerOptions: [String] {
        var seen: [String] = []
        for name in connectedProviders where !seen.contains(name) { seen.append(name) }
        for r in requests {
            let name = UsagePalette.providerName(r.mark)
            if !seen.contains(name) { seen.append(name) }
        }
        return seen.sorted()
    }
    var modelOptions: [String] {
        var seen: [String] = []
        for r in requests where !seen.contains(r.model) { seen.append(r.model) }
        return seen.sorted()
    }
    /// The order a stack is drawn in, and the order model colours fall back to.
    var models: [String] {
        var seen: [String] = []
        for r in requests where !seen.contains(r.model) { seen.append(r.model) }
        return seen
    }

    func toggle(_ value: String, in set: inout Set<String>) {
        if set.contains(value) { set.remove(value) } else { set.insert(value) }
    }

    // MARK: The chart

    /// The bars, for whatever survives the filters. Empty when nothing does, which is how the
    /// card knows to say so rather than draw an axis with nothing on it.
    /// What the chart depends on: the rows it was built from, the window, and the day asked
    /// for. A chart is the most expensive thing on the page (it buckets, then slices each
    /// bucket by model), and it was rebuilt several times per render.
    private struct ChartKey: Hashable {
        var rows: Int
        var spend: Double
        var first: String?
        var range: UsageRange
        var askedDay: Date?
        var span: UsageRange.Span
    }

    private let chartMemo = RenderMemo<ChartKey, (buckets: [UsageBucket], span: UsageRange.Span)>()

    var chart: (buckets: [UsageBucket], span: UsageRange.Span) {
        let filtered = rows
        let key = ChartKey(
            rows: filtered.count,
            spend: filtered.reduce(0) { $0 + $1.usd },
            first: filtered.first?.id,
            range: range,
            askedDay: askedDay,
            span: range.span
        )
        return chartMemo.read(key) { chartUncached(filtered) }
    }

    private func chartUncached(
        _ filtered: [UsageRequest]
    ) -> (buckets: [UsageBucket], span: UsageRange.Span) {
        guard !filtered.isEmpty else { return ([], range.span) }
        switch range.span {
        case .hour:
            return (hourBuckets(), .hour)
        case .day:
            guard let days = range.days(now: now, calendar: calendar), days.count <= 62 else {
                return (monthBuckets(), .month)
            }
            return (dayBuckets(days), .day)
        case .month:
            // All time has to pick its own grain. It was always months, so a fortnight of
            // history drew one bar for the whole period and half the plot was empty. When the
            // rows fit in a two-month plot the days themselves are the chart; months only
            // when the history is long enough to need them.
            if range == .allTime, let days = allTimeDays(), days.count <= 62 {
                return (dayBuckets(days), .day)
            }
            return (monthBuckets(), .month)
        }
    }

    /// Every day from the first row to the last, once, for an all-time chart short enough
    /// to read day by day.
    private func allTimeDays() -> [Date]? {
        let days = rows.map(\.day)
        guard let first = days.min(), let last = days.max() else { return nil }
        var out: [Date] = []
        var day = UsageClock.startOfDay(first, calendar)
        let end = UsageClock.startOfDay(last, calendar)
        while day <= end, out.count < 400 {
            out.append(day)
            day = UsageClock.add(1, day, calendar)
        }
        return out
    }

    private func hourBuckets() -> [UsageBucket] {
        let day = askedDay ?? range.days(now: now, calendar: calendar)?.first ?? UsageClock.startOfDay(now, calendar)
        let onDay = rows.filter { calendar.isDate($0.day, inSameDayAs: day) }
        let hours = onDay.map { $0.at / 60 }
        // A day is 24 hours wide, but a run of empty hours on either edge is width the bars
        // never get: at 09:00 the first third of the plot was blank, and a chart that is a
        // third empty reads as missing data rather than as a quiet morning.
        let from = hours.isEmpty ? 0 : max(0, (hours.min() ?? 0) - 1)
        let to = hours.isEmpty ? 23 : min(23, (hours.max() ?? 23) + 1)
        let stamp = UsageClock.monthDay(day, calendar)

        return (from...to).map { h in
            let label = String(format: "%02d:00", h)
            return bucket(
                label: label,
                stamp: "\(stamp), \(label)",
                rows: onDay.filter { $0.at / 60 == h }
            )
        }
    }

    private func dayBuckets(_ days: [Date]) -> [UsageBucket] {
        days.map { day in
            let label = UsageClock.monthDay(day, calendar)
            let year = UsageClock.yearLabel(day, calendar)
            let onDay = rows.filter { calendar.isDate($0.day, inSameDayAs: day) }
            return bucket(label: label, stamp: "\(label), \(year)", rows: onDay)
        }
    }

    private func monthBuckets() -> [UsageBucket] {
        var starts: [Date] = []
        if let rangeDays = range.days(now: now, calendar: calendar) {
            for day in rangeDays {
                let start = UsageClock.monthStart(day, calendar)
                if starts.last != start { starts.append(start) }
            }
        } else if let first = rows.map(\.day).min(), let last = rows.map(\.day).max() {
            // All time: every month from the first row to the last, so a month with no spend
            // is an empty column on the axis instead of a month the chart skipped.
            var month = UsageClock.monthStart(first, calendar)
            let end = UsageClock.monthStart(last, calendar)
            while month <= end {
                starts.append(month)
                guard let next = calendar.date(byAdding: .month, value: 1, to: month), next > month else { break }
                month = next
            }
        }
        return starts.map { start in
            let end = calendar.date(byAdding: .month, value: 1, to: start) ?? start
            let onMonth = rows.filter { $0.day >= start && $0.day < end }
            return bucket(
                label: UsageClock.shortMonth(start, calendar),
                stamp: UsageClock.monthName(start, calendar),
                rows: onMonth
            )
        }
    }

    private func bucket(label: String, stamp: String, rows rs: [UsageRequest]) -> UsageBucket {
        var slices: [UsageSlice] = []
        for r in rs {
            if let i = slices.firstIndex(where: { $0.model == r.model }) {
                slices[i].value += r.tokens
                slices[i].usd += r.usd
            } else {
                slices.append(UsageSlice(model: r.model, value: r.tokens, usd: r.usd))
            }
        }
        return UsageBucket(
            label: label,
            stamp: stamp,
            slices: slices.sorted { $0.value > $1.value },
            total: rs.reduce(0) { $0 + $1.tokens },
            spent: rs.reduce(0) { $0 + $1.usd }
        )
    }

    // MARK: Copying

    /// One tick state for both copies, keyed by request and by which of the two it was, so a
    /// copied id and a copied link do not light each other up. Reverts after 1.4s.
    func copy(_ text: String, key: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
        copied = key
        Task { @MainActor in
            try? await Task.sleep(nanoseconds: 1_400_000_000)
            if copied == key { copied = nil }
        }
    }
}

// MARK: - The design's own day, as a seed

extension UsageRequest {
    /// The log the reference was drawn from, dated to this machine's own calendar.
    ///
    /// The prototype hard-coded November 2026 (worksheet §13.8). Here the *rows* are the
    /// design's, so the drawing can be checked against the screenshots, but the days are today
    /// and yesterday: the chip, the card's corner, the axis and each row's stamp all derive
    /// from one date. Wiring the gateway replaces this list and nothing else.
    static var seed: [UsageRequest] {
        // The reference's log, for captures. A fresh install has no requests, and the page
        // says so rather than drawing a day of traffic nobody made.
        guard Sample.enabled else { return [] }
        let calendar = Calendar.current
        let today = UsageClock.startOfDay(Date(), calendar)
        let yesterday = UsageClock.add(-1, today, calendar)
        func at(_ h: Int, _ m: Int) -> Int { h * 60 + m }

        func row(
            _ id: String, _ h: Int, _ m: Int, _ day: Date, _ mark: String,
            _ model: String, _ tin: Double, _ tout: Double, _ cr: Double, _ cw: Double,
            _ usd: Double, _ status: Int? = nil
        ) -> UsageRequest {
            UsageRequest(
                id: id, at: at(h, m), day: day, mark: mark, model: model,
                tin: tin, tout: tout, cr: cr, cw: cw, usd: usd, status: status
            )
        }

        return [
            row("r01", 9, 12, today, "claude", "claude-sonnet-4.5", 8200, 700, 26240, 2296, 0.11),
            row("r02", 9, 48, today, "openai", "gpt-5-codex", 4100, 320, 8610, 902, 0.05),
            row("r03", 10, 26, today, "claude", "claude-opus-4.1", 15600, 1400, 49920, 4368, 0.18),
            row("r04", 11, 3, today, "cursor", "cursor-fast", 2400, 260, 0, 0, 0.02),
            row("r05", 11, 37, today, "opencode", "qwen3-coder", 21000, 1800, 0, 0, 0, 429),
            row("r06", 12, 19, today, "claude", "claude-sonnet-4.5", 6900, 610, 22080, 1932, 0.09),
            row("r07", 13, 5, today, "openai", "gpt-5-codex", 12800, 1100, 26880, 2816, 0.16),
            row("r08", 14, 22, today, "claude", "claude-opus-4.1", 18400, 1600, 58880, 5152, 0.22),
            row("r09", 15, 10, today, "cursor", "cursor-fast", 3200, 340, 0, 0, 0.03),
            row("r10", 15, 58, today, "opencode", "qwen3-coder", 14500, 1200, 0, 0, 0.19),
            row("r11", 16, 31, today, "openai", "gpt-5-codex", 9700, 820, 20370, 2134, 0.12),
            row("r12", 17, 12, today, "claude", "claude-sonnet-4.5", 11300, 980, 36160, 3164, 0.17),
            row("r13", 18, 4, today, "claude", "claude-sonnet-4.5", 19800, 1700, 63360, 5544, 0.21),
            row("r14", 18, 41, today, "claude", "claude-sonnet-4.5", 12400, 1200, 39680, 3472, 0.14),
            row("r15", 19, 5, today, "claude", "claude-haiku-4.5", 5400, 480, 17280, 1512, 0.03),
            row("r16", 19, 40, today, "openai", "gpt-5", 11200, 940, 23520, 2464, 0.14),
            row("r17", 20, 12, today, "openai", "o4-mini", 7600, 660, 15960, 1672, 0.07),
            row("r18", 20, 44, today, "cursor", "cursor-slow", 4600, 520, 0, 0, 0.05),
            row("r19", 21, 10, today, "opencode", "glm-4.6", 8300, 780, 0, 0, 0.08),
            row("r20", 12, 52, today, "commandcode", "deepseek-v3.2", 16400, 1500, 32800, 3584, 0.07),
            row("r21", 13, 41, today, "commandcode", "kimi-k2-thinking", 24800, 2100, 0, 0, 0.11),
            row("r22", 14, 58, today, "commandcode", "qwen3-max", 14200, 1100, 28400, 2900, 0.06),
            row("r23", 16, 12, today, "commandcode", "minimax-m2", 18600, 1600, 0, 0, 0.09),

            row("y01", 10, 15, yesterday, "cursor", "cursor-fast", 2100, 210, 0, 0, 0.02),
            row("y02", 14, 2, yesterday, "claude", "claude-sonnet-4.5", 9800, 900, 31360, 2744, 0.13),
            row("y03", 16, 44, yesterday, "openai", "gpt-5-codex", 16400, 1400, 34440, 3608, 0.20),
            row("y04", 11, 27, yesterday, "commandcode", "deepseek-v3.2", 12400, 1050, 24800, 2600, 0.05),
            row("y05", 17, 52, yesterday, "commandcode", "kimi-k2-thinking", 21800, 1900, 0, 0, 0.10),
        ]
    }
}
