import AppKit
import SwiftUI
import Observation

/// The app's state, sourced entirely from the Passy API.
///
/// Three reads back the whole UI: `/v1/usage` (totals, per-model, per-day),
/// `/v1/usage/activity` (the request log) and `/v1/models` (the catalogue).
/// Nothing is synthesised locally — a number on screen is a number the API
/// returned, and a tab with no data says so rather than inventing one.
@MainActor
@Observable
final class UsageStore {

    enum Phase: Equatable {
        case idle
        case loading
        case ready
        case needsSetup
        case failed(String)
    }

    // MARK: State

    /// A derived answer that survives render passes.
    ///
    /// Every page asks for its rows from `body`, and `body` runs on every hover, every
    /// keystroke and every poll. Rebuilding a list that can only change when the ledger changes
    /// is what turned a page swap into a wait: the same three hundred rows were mapped,
    /// filtered and windowed again for a mouse move.
    ///
    /// Deliberately not observable state. This is a cache, not a fact, and writing it must not
    /// schedule another render.
    private final class Memo<Value> {
        private var version = -1
        private var extra: String?
        private var stored: Value?

        func read(_ version: Int, _ extra: String? = nil, build: () -> Value) -> Value {
            if self.version == version, self.extra == extra, let stored { return stored }
            let built = build()
            self.version = version
            self.extra = extra
            stored = built
            return built
        }
    }

    private let rowsMemo = Memo<[UsageRequest]>()
    private let utilityRowsMemo = Memo<[UtilityRow]>()
    private let utilitySplitMemo = Memo<[UtilityContribution]>()
    private let catalogueRowsMemo = Memo<[CatalogueLine]>()
    /// Bumped whenever the ledger, the connections or the cards change, which is the only
    /// thing a derived list depends on.
    private var ledgerVersion = 0
    private func ledgerChanged() { ledgerVersion &+= 1 }

    private(set) var phase: Phase = .idle
    private(set) var isRefreshing = false
    /// A range the calendar picked, overriding the preset chips.
    ///
    /// Stored as two day boundaries rather than Instants: a person picks *days*, and a
    /// boundary at 14:37 would make "Nov 1 to Nov 13" cover thirteen days and a bit.
    var customFrom: Date?
    var customTo: Date?

    /// True once the gateway reported a port and the reads are pointed at it.
    private(set) var attachedToGateway = false

    private(set) var credentialSource = ""
    private(set) var endpointLabel = ""

    private(set) var totals = Totals()
    /// True when `/v1/usage/series` failed on the most recent load.
    ///
    /// Distinguishes "this key sent nothing" from "the chart could not load". Without it
    /// a failed series request rendered "No traffic in 1 day" directly above 15 requests
    /// — the panel contradicting itself, while the strip kept the numbers the same
    /// request had successfully fetched.
    private(set) var seriesUnavailable = false
    private(set) var models: [ModelLine] = []
    private(set) var activity: [ActivityLine] = []

    /// True when the window holds more rows than one read returns.
    ///
    /// A list is a page. Saying so where the list ends is the difference between a page that
    /// shows the newest thousand of two thousand requests and a page that quietly pretends
    /// they are all of them.
    var activityTruncated: Bool { activityTotal > activity.count }

    /// How many rows the current range holds, as the gateway counts them.
    ///
    /// A list is a page: forty rows over a strip reading "319 requests" is the page
    /// contradicting itself, and it should say which of the two it is drawing.
    private(set) var activityTotal = 0

    /// The ledger at the grain the spend ring divides, over every day there is.
    ///
    /// The ring used to be summed from `activity`, which is the newest forty rows. On an
    /// "All time" chip that made a ring of one model out of a ledger of four, and the
    /// per-connection lead the same way: the sample was the page's whole world. This is the
    /// complete answer, and each entry carries its days so every chip cuts it exactly.
    private(set) var spendByKey: [PassyClient.Usage.KeyRow] = []

    /// The ledger as the plan windows need it: wide enough to cover the longest window drawn.
    ///
    /// `activity` follows the Tracing range, which defaults to one day. The Utility page draws
    /// the vendor's own windows, and the longest of those is a week, so a week row was asking
    /// `activity` for seven days of rows and getting the one day that range had fetched. The
    /// percentages were the vendor's and correct; the models under them were silently the last
    /// day's only, and a connection whose models were all spent two days ago showed a week row
    /// with nothing in it.
    ///
    /// A separate read rather than a wider `activity`, because the Usage and Tracing pages list
    /// what their range says, and widening the shared array would have made a "1 day" page show
    /// thirty days of rows.
    private(set) var windowLedger: [ActivityLine] = []
    /// The rows the last refresh wrote down, drawn until this one's arrive.
    private(set) var cachedRows: [UsageRequest] = []
    /// The cards the last refresh saw, for the same reason: a row's card is a name to look
    /// up, and a launch should not print "Unassigned" until the read lands.
    private(set) var cachedCards: [Cache.Card] = []
    private(set) var daily: [Double] = []
    /// One row per day in the window, with what the header's figures are cut from.
    private(set) var days: [DayLine] = []

    struct DayLine: Identifiable, Sendable {
        var day: String
        var tokens: Double
        var requests: Double
        var cost: Double
        var id: String { day }
    }
    /// The gateway's own span log, by trace id. Usage rows say what a request cost and
    /// nothing about who paid for it; the span says the card and the connection. Joined by
    /// trace id, the Usage page prints the card a person actually used.
    private(set) var spans: [String: PassyClient.LocalSpan] = [:]

    /// Credential id to connection. A ledger row records the credential it spent, so this is
    /// what turns `custom` back into the endpoint the person actually added.
    private var connectionByKey: [String: PassyClient.ProviderRow] {
        var map: [String: PassyClient.ProviderRow] = [:]
        for provider in providers {
            map[provider.id] = provider
            if let key = provider.keyId, !key.isEmpty { map[key] = provider }
        }
        return map
    }

    /// Which connection paid for a ledger row.
    ///
    /// Two records answer this and they do not always both exist. The span names the
    /// connection outright (`passy.provider.id`), but the panel only reads the newest hundred
    /// spans while the ledger keeps far more, and a row older than that window has no span to
    /// ask. The ledger row always carries the credential it spent, so `key_id` is the answer
    /// that cannot go missing: a request is attributed by its span when there is one and by
    /// its own credential when there is not.
    ///
    /// Reading the span alone is what emptied the window cards: the newest hundred spans all
    /// belonged to a different connection than the newest ledger rows, so no row could be
    /// placed in any window, and a card with figures to show drew a bare percentage.
    private func connectionID(for line: ActivityLine) -> String? {
        if let span = line.traceId.flatMap({ spans[$0] }),
           let id = span.attrs.providerId, !id.isEmpty {
            return id
        }
        // The credential resolves to a connection, whose id is what a window is keyed by.
        if let key = line.keyId, !key.isEmpty, let provider = connectionByKey[key] {
            return provider.id
        }
        return nil
    }

    /// The brand a connection kind is drawn with. A mark, not a name: the ring's colours and
    /// the row's glyph both come from it, and a vendor slug is not a brand.
    static func brandMark(_ slug: String) -> String {
        switch slug {
        case "anthropic": return "claude"
        case "antigravity", "google", "gemini": return "gemini"
        case "openai": return "openai"
        case "copilot", "githubcopilot": return "copilot"
        case "opencode-zen", "opencode-go": return "opencode"
        case "xai", "grok": return "xai"
        case "zai", "glm": return "zai"
        default: return slug
        }
    }

    /// Usage rows as this gateway recorded them, newest first.
    ///
    /// The page used to draw the design's log here. That log is a drawing: it is fine for a
    /// screenshot and it is a lie about what crossed this machine. Every number on the page
    /// now comes from the ledger, and the seed only exists when there is nothing to read.
    var usageRows: [UsageRequest] {
        rowsMemo.read(ledgerVersion) {
            guard !activity.isEmpty else {
                return cachedRows.isEmpty ? UsageRequest.seed : cachedRows
            }
            return activityMapped()
        }
    }

    private func activityMapped() -> [UsageRequest] {
        let calendar = Calendar.current
        return activity.map { line in
            let day = UsageClock.startOfDay(line.at, calendar)
            let span = line.traceId.flatMap { spans[$0] }
            // The name the caller used, when the span has it. The ledger stores the
            // provider's own id, which for a custom endpoint carries the vendor's path
            // (`custom/deepseek-ai/DeepSeek-V4-Flash`); stripping one segment printed
            // `deepseek-ai/DeepSeek-V4-Flash`, a name nobody typed and Passy never served.
            // Which connection this went through. The span says it outright; the ledger row
            // says it by credential, which is the only way a row written before the span
            // carried a name can still be attributed.
            let connection = line.keyId.flatMap { connectionByKey[$0] }
            let mark = span?.attrs.provider ?? connection.map { Self.brandMark($0.provider) } ?? line.provider
            let requested = span?.attrs.requestModel?.trimmingCharacters(in: .whitespaces) ?? ""
            let short = requested.isEmpty
                ? (line.model.contains("/")
                    ? String(line.model.split(separator: "/").dropFirst().joined(separator: "/"))
                    : line.model)
                : requested
            return UsageRequest(
                id: line.id,
                at: UsageClock.minutes(line.at, calendar),
                day: day,
                mark: mark,
                providerName: span?.attrs.providerName ?? connection?.name,
                cardID: span?.attrs.cardId,
                cardName: span?.attrs.card,
                model: short,
                tin: line.tokensIn,
                tout: line.tokensOut,
                // The ledger first: it is the bill. A span only knows what it was told, and
                // it is absent on this machine whenever tracing is off.
                cr: line.cacheRead > 0 ? line.cacheRead : (span?.attrs.cacheRead ?? 0),
                cw: line.cacheWrite > 0 ? line.cacheWrite : (span?.attrs.cacheCreate ?? 0),
                usd: line.cost,
                status: span.map { $0.status >= 400 ? $0.status : nil } ?? nil
            )
        }
    }

    /// The ledger, as the spend card's ring reads it: one slice per model, with the
    /// connection and the card that served it.
    ///
    /// Read from the gateway's own aggregate rather than from `activity`. Those rows are a
    /// page, and summing a page is how an "All time" ring came out as one model: the newest
    /// forty requests were the only ones it had ever seen. Every entry here carries its days,
    /// so a chip cuts it exactly and instantly.
    func utilityContributions(
        in range: UsageRange = .allTime,
        now: Date = Date(),
        calendar: Calendar = .current
    ) -> [UtilityContribution] {
        utilitySplitMemo.read(ledgerVersion, range.rawValue) {
            utilityContributionsUncached(in: range, now: now, calendar: calendar)
        }
    }

    private func utilityContributionsUncached(
        in range: UsageRange,
        now: Date,
        calendar: Calendar
    ) -> [UtilityContribution] {
        let keep = Self.dayKeep(range, now: now, calendar: calendar)
        var order: [String] = []
        var sums: [String: (tokens: Double, usd: Double, mark: String, provider: String, card: String)] = [:]
        for entry in spendByKey {
            var tokens = 0.0
            var usd = 0.0
            // A read that predates the day split has no days; its figures are the whole range,
            // which is what All time keeps anyway.
            if let days = entry.days, !days.isEmpty {
                for day in days {
                    guard let at = Self.dayDate(day.day, calendar: calendar), keep(at) else { continue }
                    tokens += day.tokens
                    usd += day.cost
                }
            } else if range.coversEverything {
                tokens = entry.tokens
                usd = entry.cost
            }
            guard tokens > 0 || usd > 0 else { continue }

            // The label the list prints for the same model: the wire id without the vendor
            // namespace in front of it.
            let model = entry.model.contains("/")
                ? String(entry.model.split(separator: "/").dropFirst().joined(separator: "/"))
                : entry.model
            // The connection says which account spent it; the family slug only says whose
            // endpoints these are, and two custom endpoints share it.
            let connection = entry.keyId.flatMap { connectionByKey[$0] }
            let mark = connection.map { Self.brandMark($0.provider) }
                ?? Self.brandMark(entry.provider ?? "")
            let provider = connection?.name ?? UsagePalette.providerName(mark)
            let card = entry.cardId.flatMap { id in usageCards.first { $0.id == id }?.name } ?? ""

            var sum = sums[model] ?? (tokens: 0, usd: 0, mark: mark, provider: provider, card: card)
            if sums[model] == nil { order.append(model) }
            sum.tokens += tokens
            sum.usd += usd
            // A model served by two connections is named by the first one that spent, which is
            // the same rule the rows follow when a card is asked for.
            sums[model] = sum
        }
        return order.compactMap { model in
            guard let sum = sums[model] else { return nil }
            return UtilityContribution(
                id: model,
                model: model,
                provider: sum.provider,
                providerMark: sum.mark,
                card: sum.card,
                tokens: sum.tokens,
                usd: sum.usd
            )
        }
    }

    /// A `yyyy-MM-dd` day, as the gateway writes it, at the start of that day here.
    static func dayDate(_ text: String, calendar: Calendar) -> Date? {
        let parts = text.split(separator: "-")
        guard parts.count == 3,
              let year = Int(parts[0]), let month = Int(parts[1]), let day = Int(parts[2])
        else { return nil }
        var components = DateComponents()
        components.year = year
        components.month = month
        components.day = day
        return calendar.date(from: components).map { calendar.startOfDay(for: $0) }
    }

    /// The days a range covers, as a test. `nil` from `days` is every day there is, which is
    /// what All-time means: no set to test, so nothing is dropped.
    static func dayWithin(_ range: UsageRange, now: Date, calendar: Calendar) -> (Date) -> Bool {
        guard let days = range.days(now: now, calendar: calendar) else { return { _ in true } }
        let set = Set(days)
        return { set.contains($0) }
    }

    /// A window as a test over instants, without a calendar round trip per row.
    static func dayKeep(_ range: UsageRange, now: Date, calendar: Calendar) -> (Date) -> Bool {
        guard let span = daySpan(range, now: now, calendar: calendar) else { return { _ in true } }
        return { $0 >= span.0 && $0 < span.1 }
    }

    /// The same window as `dayWithin`, as half-open bounds on an instant.
    ///
    /// `nil` for All time, which has no bounds. Every chip's days are contiguous, so the test
    /// needs no calendar work per row: asking the calendar for each row's midnight cost three
    /// microseconds a line, and the Unit page does it over two thousand lines to draw seven.
    static func daySpan(_ range: UsageRange, now: Date, calendar: Calendar) -> (Date, Date)? {
        guard let days = range.days(now: now, calendar: calendar),
              let start = days.first, let last = days.last
        else { return nil }
        let end = calendar.date(byAdding: .day, value: 1, to: calendar.startOfDay(for: last)) ?? last
        return (calendar.startOfDay(for: start), end)
    }

    // MARK: The last known state

    /// What the pages draw before the gateway answers.
    ///
    /// Every page used to open empty and fill in when its reads landed, which on a cold
    /// launch is a panel with nothing on it for a second or more: a machine holding a day of
    /// traffic looked like a machine holding none. This is the same state, written to disk
    /// after every refresh and read at launch, so the first frame is the last truth and the
    /// refresh replaces it when it arrives. A failed refresh changes nothing.
    struct Cache: Codable {
        var rows: [UsageRequest]
        var providers: [PassyClient.ProviderRow]
        var cards: [Card]
        var savedAt: String
        /// The windows and the spend they carry, from the last read.
        ///
        /// Optional so a cache written before these existed still decodes: a stale file is a
        /// slow first frame, a failed decode is no frame at all.
        ///
        /// They are cached because they were the part of the panel that was still blank on
        /// the first open of a new build. Rows, connections and cards were already drawn from
        /// the last session while the live read ran; the spend windows were not, so the
        /// Utility page opened on zeros and filled in a second or two later, which reads as
        /// the app having no data rather than as it catching up.
        var plans: [String: PassyClient.PlanProvider]?
        var limits: [PassyClient.ProviderLimit]?

        struct Card: Codable {
            var id: String
            var name: String
        }
    }

    @MainActor private static var cacheURL: URL {
        GatewayController.configDir.appendingPathComponent("usage-cache.json")
    }

    func loadCache() {
        guard let data = try? Data(contentsOf: Self.cacheURL),
              let cache = try? JSONDecoder().decode(Cache.self, from: data)
        else { return }
        if activity.isEmpty { cachedRows = cache.rows }
        if providers.isEmpty { providers = cache.providers }
        if keys.isEmpty { cachedCards = cache.cards }
        if planProviders.isEmpty, let plans = cache.plans { planProviders = plans }
        if providerLimits.isEmpty, let limits = cache.limits {
            providerLimits = Dictionary(
                limits.map { ($0.provider.lowercased(), $0) },
                uniquingKeysWith: { _, latest in latest }
            )
        }
        if phase == .idle, !cache.rows.isEmpty { phase = .ready }
        // The cache is data too: the first frame derives from it, before any read lands.
        ledgerChanged()
    }

    private func saveCache() {
        let cache = Cache(
            rows: usageRows,
            providers: providers,
            cards: usageCards.map { Cache.Card(id: $0.id, name: $0.name) },
            savedAt: ISO8601DateFormatter().string(from: Date()),
            plans: planProviders,
            limits: Array(providerLimits.values)
        )
        guard let data = try? JSONEncoder().encode(cache) else { return }
        try? data.write(to: Self.cacheURL, options: [.atomic])
        // Spend history in miniature: 0600, like the database the gateway keeps.
        try? FileManager.default.setAttributes(
            [.posixPermissions: 0o600], ofItemAtPath: Self.cacheURL.path
        )
    }

    /// Keep the panel current in the background, at two speeds.
    ///
    /// The panel is a window, not a snapshot: a request sent half a minute ago belongs in it
    /// without a relaunch, and nothing already drawn is cleared while a read is in flight.
    ///
    /// This used to re-read all twelve endpoints every minute, which is the same work a cold
    /// start does, forever, for a catalogue that changes when somebody signs in. The two
    /// tiers now tick on their own clocks: the ledger every half minute because that is what
    /// "live" has to mean, and the catalogues every ten minutes because re-reading 457 models
    /// every minute cannot produce a different answer.
    ///
    /// A tick only fires when its tier is actually due, so a page opened in between finds the
    /// data already there and asks for nothing.
    func startPolling() {
        guard pollTask == nil else { return }
        pollTask = Task { [weak self] in
            while !Task.isCancelled {
                // The shortest interval is the loop's own tick; the slow tier decides on its
                // own whether this tick is one of its own.
                try? await Task.sleep(for: .seconds(DataPolicy.fastInterval))
                guard let self, !Task.isCancelled else { return }
                let tier: LoadTier = DataPolicy.isFresh(
                    self.slowLoadedAt, within: DataPolicy.slowInterval
                ) ? .fast : .all
                await self.reload(initial: false, tier: tier)
            }
        }
    }

    /// The limits page, one row per connection.
    ///
    /// This page used to draw itself only from a capture's data, so a machine with five
    /// connections said "No limits yet": every row needs a period to sit in, and the period
    /// is not something a person has to set before the row can exist. Each connection gets
    /// its own row, uncapped and on a 30 day window, with the tokens and dollars it has
    /// really spent under that window. Setting a cap fills the same row in.
    func utilityRows(
        in range: UsageRange = .allTime,
        now: Date = Date(),
        calendar: Calendar = .current
    ) -> [UtilityRow] {
        utilityRowsMemo.read(ledgerVersion, range.rawValue) {
            utilityRowsUncached(in: range, now: now, calendar: calendar)
        }
    }

    private func utilityRowsUncached(
        in range: UsageRange,
        now: Date,
        calendar: Calendar
    ) -> [UtilityRow] {
        let keep = Self.dayKeep(range, now: now, calendar: calendar)
        // One pass over the wide ledger, grouped by connection. Every row below asks for its
        // own lines several times: once per window it draws, and again for the first request
        // inside a window that has not started. Each of those asks was a full scan of two
        // thousand rows with a credential lookup per row, and the page paid it on every open.
        var linesByConnection: [String: [ActivityLine]] = [:]
        for line in ledgerForWindows {
            guard let id = connectionID(for: line) else { continue }
            linesByConnection[id, default: []].append(line)
        }
        struct Totals {
            var tokens = 0.0
            var usd = 0.0
            var models: [String: Double] = [:]
            /// What each model's tokens were worth at published rates. A subscription's rows
            /// are about value, so the split is money as well as volume: two models can move
            /// the same tokens and be worth ten times apart.
            var modelUSD: [String: Double] = [:]
        }
        var byConnection: [String: Totals] = [:]
        for line in activity where keep(line.at) {
            guard let id = connectionID(for: line) else { continue }
            var totals = byConnection[id] ?? Totals()
            let tokens = line.tokensIn + line.tokensOut
            totals.tokens += tokens
            totals.usd += line.cost
            totals.models[line.shortName, default: 0] += tokens
            totals.modelUSD[line.shortName, default: 0] += line.cost
            byConnection[id] = totals
        }
        var seen = Set<String>()
        return providers.compactMap { provider -> UtilityRow? in
            let totals = byConnection[provider.id] ?? Totals()
            let account = provider.account?.trimmingCharacters(in: .whitespaces) ?? ""
            let tail = provider.tail?.trimmingCharacters(in: .whitespaces) ?? ""
            // The plan a connection was imported with, or the plan its vendor names when it
            // reads the allowance. Antigravity's import has no plan to store: the vendor only
            // says which tier it is when it is asked what is left, so the row read
            // "a bare address" while every other subscription read "Pro (…)".
            let stored = (provider.plan ?? "").trimmingCharacters(in: .whitespaces)
            let read = (planEntry(for: provider.provider)?.plan ?? "")
                .trimmingCharacters(in: .whitespaces)
            let tier = stored.isEmpty ? read : stored
            let plan: String
            if !account.isEmpty {
                // The plan first, the address after: "Pro (me@example.com)". The address
                // alone said who, never which plan, and the panel's other pages already put
                // the tier in front of it.
                // Brackets around the address, as a person writes it: "Free (me@example.com)".
                plan = tier.isEmpty
                    ? account
                    : "\(tier.prefix(1).uppercased() + tier.dropFirst()) (\(account))"
            } else if provider.keyState == "refused" {
                // Before the tail, or the branch never runs: every key connection has four
                // characters to show, so "••••7g0w" would have answered for a credential the
                // vendor is refusing. The state is the thing to say first; the last four
                // characters say which key it is, which only matters once one works.
                plan = "Key expired"
            } else if provider.keyState == "invalid" {
                // Not a key at all: the address of the endpoint was pasted into the key box.
                // Said plainly, because "Key expired" would send the person to the vendor to
                // renew something that was never a credential.
                plan = "Not a key"
            } else if provider.keyState == "missing" {
                plan = "Key missing"
            } else if !tail.isEmpty {
                // The cards page's own form: the hidden characters, then the four that show.
                plan = "••••" + tail
            } else {
                plan = provider.name
            }
            // One row per account. A document that grew a second connection for the same
            // login -- which is what a re-import used to do -- drew the same account twice
            // here, and the page is a list of what you pay for, not of what got imported.
            let key = "\(provider.name)|\(plan)"
            guard seen.insert(key).inserted else { return nil }
            // A subscription's row is the vendor's answer about its plan, so the vendor's own
            // refusal travels with it: a gauge beside "the login expired" said two things at
            // once, and the gauge was the wrong one. An API key has no plan to read and gets
            // neither, which is how the row knows not to apologise for anything.
            //
            // "A key cannot have a plan" was true of the vendors this page was built against and
            // false of the ones added later: Command Code and OpenCode Go sell a token that is a
            // plan, and they drew as key rows with no gauge even though the gateway was reading
            // both. The catalogue already decides which of its two lists a provider belongs on,
            // so that is the question asked here rather than the credential's shape.
            let subscription = provider.isSubscription
            let entry = subscription ? planEntry(for: provider.provider) : nil
            let windows = subscription
                ? planWindows(
                    for: provider.provider,
                    connection: provider.id,
                    lines: linesByConnection[provider.id] ?? []
                )
                : []
            // The placeholder is not an error: a subscription with no reader yet has an
            // honest blank, and a row that offered "Sign in" for it would be wrong.
            let planError: String? = {
                guard let raw = entry?.error, !raw.isEmpty, raw != Self.planNotMeasured else {
                    return nil
                }
                return Self.readablePlanError(raw, provider: provider.provider)
            }()
            return UtilityRow(
                id: provider.id,
                name: provider.name,
                plan: plan,
                // A connection is either a provider this app knows by name or a custom
                // endpoint, and the two must never look alike: the mark says which list the
                // row came from. This used to resolve a custom connection's *name* through the
                // vendor families, so a custom endpoint someone called "Passy" — entered as a
                // URL, long before the app had a row for its own gateway — wore the preset's
                // mark. Naming a custom connection after a vendor is not the same as it being
                // that vendor.
                mark: .brand(provider.provider),
                windows: windows,
                // The month is the part of a subscription a vendor never reports: Claude says
                // session and week, Google says a weekly pool, and neither has a monthly
                // allowance to read. So this line is our own 30 days, from the ledger: the
                // tokens it served and what they would have cost. `used` stays unknown rather
                // than becoming a percentage of a cap nobody publishes.
                month: UtilityMonth(
                    spent: totals.usd,
                    // No percentage, ever. A vendor that publishes a monthly allowance states it
                    // itself and it arrives as one of the windows above; the rest publish none,
                    // and dividing our own spend by what the plan was worth invented a limit
                    // nobody was ever given. Antigravity's week is the whole of its allowance.
                    used: -1,
                    tokens: totals.models.reduce(0) { $0 + $1.value },
                    models: totals.models
                        .map { name, tokens in
                            UtilityFigure(
                                name: name,
                                weight: totals.modelUSD[name] ?? 0,
                                tokens: tokens
                            )
                        }
                        .sorted { $0.tokens > $1.tokens }
                ),
                // A period, not a limit. The row draws "Usage (30d)" with an empty gauge and
                // the figures it does know, and a cap turns the same row into a balance.
                cap: UtilityCap(limit: nil, interval: .month),
                spent: totals.usd,
                models: totals.models
                    .map { name, tokens in
                        UtilityFigure(
                            name: name,
                            // Priced when the catalogue knew a rate, otherwise the volume is
                            // the only weight there is.
                            weight: totals.modelUSD[name] ?? 0,
                            tokens: tokens
                        )
                    }
                    .sorted { $0.tokens > $1.tokens },
                error: planError,
                valueUSD: entry?.valueUSD,
                unpricedTokens: entry?.unpricedTokens
            )
        }
    }

    /// The cards the gateway knows, in the shape this page resolves a row's card by id.
    /// Loaded with the keys, so a row can print the card that really paid instead of
    /// "Unassigned" on every line of a page whose own Cards tab lists two cards.
    var usageCards: [UsageCard] {
        if keys.isEmpty {
            return cachedCards.map { UsageCard(id: $0.id, name: $0.name, marks: [], traceIDs: []) }
        }
        return keys.map { UsageCard(id: $0.id, name: $0.name, marks: [], traceIDs: []) }
    }

    private(set) var catalogue: [CatalogueLine] = []

    /// How many models the catalogue actually names. A router answers one line per route, so
    /// `claude-haiku-4-5` and `aws-bedrock/claude-haiku-4-5` are two lines and one model; the
    /// header counts models, because that is what the page below it drew.
    var catalogueModels: Int {
        Set(catalogue.map { ($0.id.split(separator: "/").last.map(String.init) ?? $0.id).lowercased() }).count
    }
    private(set) var keys: [KeyLine] = []
    private(set) var providers: [PassyClient.ProviderRow] = []
    /// Tokens per quota window per provider connection, from `/v1/usage/limits`.
    /// Keyed by the provider slug lowercased, because a connection stores the slug and
    /// the usage rows carry it as the model id's prefix.
    private(set) var providerLimits: [String: PassyClient.ProviderLimit] = [:]
    /// What each vendor answered about its plan, from `/v1/usage/plan`, keyed by the panel's
    /// own connection family ("anthropic", "openai"). The payload names its readers
    /// ("claude", "codex"), and those are the same vendor under another word, so the two are
    /// reconciled once in `planEntry(for:)` rather than in every row.
    private(set) var planProviders: [String: PassyClient.PlanProvider] = [:]
    /// Trace export target + presets, or nil when nothing is configured.
    private(set) var traceExport: PassyClient.TraceExport.Target?
    private(set) var traceExportPresets: [String: PassyClient.TraceExport.Preset] = [:]
    private(set) var isWorkingOnExport = false
    var exportError: String?
    private(set) var isWorkingOnProvider = false
    /// The model whose switch is in flight, so one row shows feedback and the other
    /// ninety-four stay live.
    private(set) var pendingModel: String?
    var providerError: String?
    /// The row whose sign-in is open in a browser, so one row can say "waiting" while the
    /// rest stay live. A single value because a person finishes one login at a time.
    private(set) var signInProvider: String?
    /// The logins this machine already has. Read on every reload because a person may sign
    /// in with a CLI while the panel is open, and a stale "not found" is the one state that
    /// makes the button look broken.
    var subscriptionLogins: [PassyClient.SubscriptionLogin] = []
    var modelError: String?

    /// Appearance. Persisted, because a menubar utility that resets on every launch
    /// would have the user re-picking it twenty times a day.
    var theme: Passy.Theme = UsageStore.storedTheme {
        didSet { UserDefaults.standard.set(theme.rawValue, forKey: Self.themeKey) }
    }

    private static let themeKey = "passy.theme"

    private static var storedTheme: Passy.Theme {
        guard let raw = UserDefaults.standard.string(forKey: themeKey),
              let stored = Passy.Theme(rawValue: raw) else { return .dark }
        return stored
    }

    /// Whether pages open at their content, with the search and filter row above the
    /// fold. Off by default, so a page still opens with its tools in reach.
    var scrollUpForTools: Bool = UsageStore.storedScrollUpForTools {
        didSet { UserDefaults.standard.set(scrollUpForTools, forKey: Self.scrollUpForToolsKey) }
    }

    private static let scrollUpForToolsKey = "passy.pages.scrollUpForTools"

    private static var storedScrollUpForTools: Bool {
        UserDefaults.standard.bool(forKey: scrollUpForToolsKey)
    }

    func toggleTheme() {
        theme = theme.next
    }
    /// Stacked trace series — per-bucket volume split by model.
    private(set) var series: [TraceBucket] = []
    private(set) var seriesModels: [String] = []
    private(set) var seriesBucketLabel = "hour"

    /// The window every number on the panel describes.
    ///
    /// Set from the Tracing tab's control, but deliberately not private to it: the
    /// stat strip, the model rows and the request list all come from the same fetch,
    /// so showing 30-day totals above a 1-day chart would be two answers to the same
    /// question. Narrowing on Tracing therefore narrows everything, and the surfaces
    /// that print a period (the empty states) read this label rather than a literal.
    /// A window a capture asked for, which no chip on either page offers.
    ///
    /// The chips are calendar shaped ("this week", "all time") and this is not: `--range 7d`
    /// is seven rolling days, which is a different question from "last week". It is set by
    /// the snapshot harness and by nothing else, so a page never has to know it is being
    /// photographed.
    var windowOverride: PassyClient.Window?
    var windowOverrideLabel: String?

    /// Set by the snapshot harness: an override, then a fast read.
    func applyWindowOverride(_ window: PassyClient.Window, label: String) {
        windowOverride = window
        windowOverrideLabel = label
        Task { await loadRange() }
    }
    /// Set once by `createKey` and cleared when the user dismisses it. The server
    /// keeps only an encrypted form, so this is the single chance to copy it.
    private(set) var freshToken: CreatedKey?
    private(set) var keyError: String?
    private(set) var isWorkingOnKey = false
    private(set) var lastUpdated: Date?

    // MARK: Shapes

    struct Totals {
        var tokens: Double = 0
        var inputTokens: Double = 0
        var outputTokens: Double = 0
        var requests: Double = 0
        var cost: Double = 0
        var listCost: Double = 0
    }

    struct ModelLine: Identifiable {
        var id: String { model }
        var model: String
        var tokens: Double
        var requests: Double
        var cost: Double
        var share: Double
        /// The halves of the traffic, which is the whole reason a per-model table is
        /// worth a page: the same token count can be a cache hit or a cache write, and
        /// those cost different amounts of money.
        var input: Double = 0
        var cacheRead: Double = 0
        var cacheWrite: Double = 0
        var output: Double = 0

        var provider: String {
            String(model.split(separator: "/").first ?? "unknown")
        }
        var shortName: String {
            model.split(separator: "/").last.map(String.init) ?? model
        }
    }

    struct ActivityLine: Identifiable {
        var id: String
        var at: Date
        var model: String
        var tokensIn: Double
        var tokensOut: Double
        var cost: Double
        var isSpillover: Bool
        /// `standard` / `premium` / `custom` / `spillover`, when the API said.
        var kind: String?
        /// Provider request id. The one field that lets a row be correlated with a
        /// log line or a provider's dashboard, so it is surfaced rather than parsed
        /// and dropped.
        var requestId: String?
        /// Cache tokens, as the provider billed them.
        var cacheRead: Double
        var cacheWrite: Double
        /// The credential that paid. Names the connection, which the vendor slug cannot:
        /// two custom endpoints share `custom`, so both printed as "Custom provider".
        var keyId: String?
        var traceId: String?

        var provider: String {
            String(model.split(separator: "/").first ?? "unknown")
        }
        var shortName: String {
            model.split(separator: "/").last.map(String.init) ?? model
        }
    }

    struct CatalogueLine: Identifiable {
        var id: String
        var provider: String
        var supportsVision: Bool
        /// Can be asked to think before answering.
        var supportsThinking: Bool
        var contextLength: Int?
        var isFree: Bool
        var isDisabled: Bool = false

        var shortName: String {
            id.split(separator: "/").last.map(String.init) ?? id
        }
    }

    struct TraceBucket: Identifiable {
        var id: String { start }
        var start: String
        var label: String
        var tokens: Double
        var requests: Double
        var cost: Double
        var segments: [TraceSegment]
    }

    struct TraceSegment: Identifiable {
        var id: String { model }
        var model: String
        var tokens: Double
        var requests: Double
        var cost: Double

        var shortName: String {
            model.split(separator: "/").last.map(String.init) ?? model
        }
    }

    struct KeyLine: Identifiable {
        var id: String
        var name: String
        var isActive: Bool
        var isSelf: Bool
        var isChild: Bool
        var isTrial: Bool
        var createdAt: String
        var lastUsedAt: String?
        var usageLimit: Double?
        var spent: Double
        var tokens: Double
        var cost: Double
        var requests: Double

        /// Fraction of the key's budget used, when it has one.
        var budgetFraction: Double? {
            guard let usageLimit, usageLimit > 0 else { return nil }
            return min(1, max(0, spent / usageLimit))
        }
    }

    struct CreatedKey: Identifiable {
        var id: String { name + token }
        var name: String
        var token: String
        var usageLimit: Double?
    }

    // MARK: Plumbing

    private var client: PassyClient?
    private var refreshTask: Task<Void, Never>?
    private var pollTask: Task<Void, Never>?

    var statusLine: String {
        guard let lastUpdated else { return phase == .loading ? "connecting" : "offline" }
        let seconds = Int(Date().timeIntervalSince(lastUpdated))
        if seconds < 5 { return "Updated just now" }
        if seconds < 60 { return "Updated \(seconds)s ago" }
        let minutes = seconds / 60
        if minutes < 60 { return "Updated \(minutes)m ago" }
        return "Updated \(minutes / 60)h ago"
    }

    var isLive: Bool {
        guard let lastUpdated else { return false }
        return Date().timeIntervalSince(lastUpdated) < 120
    }

    var visionCount: Int { catalogue.filter(\.supportsVision).count }

    // MARK: Catalogue filter
    //
    // The count lives in the panel header now, beside the title that names the list, so
    // the filter state has to live where both can read it. Kept in the store rather than
    // the view: the header and the tab are two views of one question.
    var catalogueQuery = ""
    var visionOnly = false
    /// Providers the list is narrowed to. Empty means no provider filter, which is not the
    /// same as "all selected" — one is a state the user chose, the other is the default.
    var selectedProviders: Set<String> = []

    /// Every provider in the catalogue, once, in the order the rows use.
    var providerOptions: [String] {
        Array(Set(catalogue.map(\.provider))).sorted { $0.localizedCaseInsensitiveCompare($1) == .orderedAscending }
    }

    var isCatalogueFiltered: Bool {
        !catalogueQuery.isEmpty
            || visionOnly
            || !selectedProviders.isEmpty
            || catalogueKindFilter != nil
    }

    /// The filters that are doing something, for the empty state's second line. The query
    /// is not one of them: "no models match" already quotes it, and listing it again reads
    /// as two separate complaints.
    var isCatalogueFilteredWithoutQuery: Bool {
        visionOnly || !selectedProviders.isEmpty || catalogueKindFilter != nil
    }

    func providerLimit(for provider: String) -> PassyClient.ProviderLimit? {
        providerLimits[provider.lowercased()]
    }

    /// The vendor's plan answer for one connection, if there is one.
    ///
    /// The payload carries the vendor twice over: an entry named after the reader that asked
    /// ("claude", "codex") and an entry named after what a connection stores ("anthropic",
    /// "openai"). They are one vendor, so the two are reconciled here, once, instead of in
    /// every row builder. An entry that answered with windows wins; failing that, a real
    /// reason wins over the placeholder that stands for "no reader has looked yet".
    func planEntry(for provider: String) -> PassyClient.PlanProvider? {
        let candidates = [planProviders[provider.lowercased()], planProviders[Self.planFamily(provider)]]
            .compactMap { $0 }
        guard !candidates.isEmpty else { return nil }
        if let answered = candidates.first(where: { !($0.windows ?? []).isEmpty }) { return answered }
        if let reason = candidates.first(where: {
            guard let error = $0.error, !error.isEmpty else { return false }
            return error != Self.planNotMeasured
        }) {
            return reason
        }
        return candidates[0]
    }

    /// The gateway's placeholder for a subscription no reader has looked at yet. It is an
    /// honest blank, not a failure, so it must not become an error line offering to sign in.
    static let planNotMeasured = "not measured yet"

    /// A plan's windows in the shape this page draws.
    ///
    /// `used` is a percentage because the gauge is one: a window the vendor reports in tokens
    /// or credits is left out rather than drawn to the wrong scale. The vendor's own window
    /// name is the label, because naming four vendors' windows from a table is a table that
    /// goes stale while the vendors do not.
    func planWindows(for provider: String, connection: String) -> [UtilityWindow] {
        planWindows(for: provider, connection: connection, lines: nil)
    }

    /// `lines` is the connection's own slice of the wide ledger, when the caller already has
    /// it: the ring's page builds it once for every row instead of once per window.
    func planWindows(
        for provider: String,
        connection: String,
        lines: [ActivityLine]?
    ) -> [UtilityWindow] {
        guard let entry = planEntry(for: provider), let windows = entry.windows else { return [] }
        // A vendor reports a percentage and never the volume behind it, so a window row had a
        // blank token column, a flat bar and "tokens 0" on its card while the ring above it
        // listed the very models that were spent in that window. The ledger knows them, and it
        // knows when: the span of the window is the filter.
        let ledger = windowFigures(lines ?? linesFor(connection))
        let now = Date()
        // A vendor that reports one bucket per model turns a plan row into nineteen identical
        // lines: Antigravity returns a quota for every model it serves, all drawing on the same
        // pool. When every window agrees on both the figure and the reset, they are one window
        // with a count, not nineteen rows that say the same thing.
        if windows.count >= 6 {
            let used = Set(windows.map { Int($0.used.rounded()) })
            let resets = Set(windows.map { $0.resetsAt ?? "" })
            if used.count == 1, resets.count == 1, let only = used.first {
                let minutes = Self.minutesUntil(resets.first, from: now)
                return [UtilityWindow(
                    id: "\(provider.lowercased()):models",
                    label: "Models",
                    sub: "",
                    span: Double(Self.windowMinutes("", span: windows.first?.spanMinutes) ?? 0),
                    used: only,
                    resetIn: minutes,
                    models: []
                )]
            }
        }
        return windows.compactMap { window in
            guard window.unit == "percent" else { return nil }
            // A rolling window whose reset has already passed has started again, and the
            // vendor's stamp is for the old one. Counting to a moment in the past printed no
            // countdown at all, which is how a row at "0%" lost the only figure that said
            // when it starts over. The next boundary is the same span later, on the vendor's
            // own arithmetic rather than a guess.
            var minutes = Self.rollForward(
                window.resetsAt,
                span: Self.windowMinutes(window.kind, span: window.spanMinutes),
                from: now
            )
            if minutes <= 0, let span = Self.windowMinutes(window.kind, span: window.spanMinutes) {
                // Claude leaves the five hour stamp out when the window has not started, and
                // a zero date is not a reset. The window begins on the first request, so the
                // ledger knows: count from that first request, or say the whole window is
                // still ahead when there has been none.
                minutes = Self.windowCountdown(
                    span: span,
                    firstUse: self.firstUse(in: lines ?? linesFor(connection), within: span, from: now),
                    from: now
                )
            }
            return UtilityWindow(
                id: "\(provider.lowercased()):\(window.kind)",
                label: window.label ?? Self.windowLabel(window.kind, span: window.spanMinutes),
                sub: Self.windowSpan(window.kind, span: window.spanMinutes),
                span: Double(Self.windowMinutes(window.kind, span: window.spanMinutes) ?? 0),
                used: Int(window.used.rounded()),
                resetIn: minutes,
                models: Self.windowMinutes(window.kind, span: window.spanMinutes).map { ledger($0) } ?? []
            )
        }
    }

    /// The countdown a rolling window has when the vendor sent no usable stamp.
    ///
    /// A five hour window runs from the first request inside it, so the reset is that request
    /// plus five hours. Before any request there is a full window to spend, which is a fact
    /// about the window rather than a guess about traffic.
    static func windowCountdown(span: Int, firstUse: Date?, from now: Date) -> Double {
        let length = Double(span)
        guard let firstUse else { return length }
        let spent = now.timeIntervalSince(firstUse) / 60
        return max(0, length - spent)
    }

    /// The ledger the plan windows read.
    ///
    /// The wide read when it has answered, the ranged one otherwise. A gateway that does not
    /// answer the wide read leaves the page drawing what it drew before rather than nothing.
    private var ledgerForWindows: [ActivityLine] {
        windowLedger.isEmpty ? activity : windowLedger
    }

    /// One connection's own lines out of the wide ledger.
    private func linesFor(_ connection: String) -> [ActivityLine] {
        ledgerForWindows.filter { connectionID(for: $0) == connection }
    }

    /// The first request this connection made inside a rolling window, if it made one.
    private func firstUse(in lines: [ActivityLine], within minutes: Int, from now: Date) -> Date? {
        let cutoff = now.addingTimeInterval(-Double(minutes) * 60)
        var first: Date?
        for line in lines where line.at >= cutoff {
            if first == nil || line.at < first! { first = line.at }
        }
        return first
    }

    /// How long a window is, in minutes, when the name says it plainly.
    ///
    /// The ledger can only answer "what was spent in this window" for a span it can compute.
    /// A vendor name that does not carry one gets no figures rather than a guess.
    static func windowMinutes(_ kind: String, span: Int? = nil) -> Int? {
        if let span, span > 0 { return span }
        switch kind.lowercased() {
        case "five_hour", "five_hour_limit", "primary": return 5 * 60
        case "seven_day", "seven_day_opus", "seven_day_sonnet", "seven_day_oauth_apps", "secondary":
            return 7 * 24 * 60
        default: return nil
        }
    }

    /// The ledger's figures for one connection over the last `minutes`, per model.
    ///
    /// Money is the weight so a window's bar splits the way the spend ring above it does, and
    /// tokens are the count the row prints. Only a request the ledger can place inside the
    /// window counts: the window's own reset time is not a record of when anything happened.
    private func windowFigures(_ lines: [ActivityLine]) -> (Int) -> [UtilityFigure] {
        { minutes in
            guard minutes > 0 else { return [] }
            let cutoff = Date().addingTimeInterval(-Double(minutes) * 60)
            var order: [String] = []
            var tokens: [String: Double] = [:]
            var usd: [String: Double] = [:]
            // The wide ledger, not `activity`: this is asked for a week as often as for five
            // hours, and `activity` only holds what the Tracing range fetched.
            for line in lines where line.at >= cutoff {
                let name = line.shortName
                if tokens[name] == nil { order.append(name) }
                tokens[name, default: 0] += line.tokensIn + line.tokensOut
                usd[name, default: 0] += line.cost
            }
            return order.compactMap { name in
                guard let moved = tokens[name], moved > 0 else { return nil }
                return UtilityFigure(name: name, weight: usd[name] ?? 0, tokens: moved)
            }
            .sorted { $0.tokens > $1.tokens }
        }
    }

    /// A vendor's window name as words: `five_hour` is "Session", `primary` is "Primary".
    static func windowLabel(_ kind: String, span: Int? = nil) -> String {
        // The length the vendor stated wins over its name for a window. A vendor's names are
        // slots: Codex's month is "primary", and read as a name that is a Session with a month
        // countdown under it.
        if let span, span > 0 {
            if span <= 6 * 60 { return "Session" }
            if span <= 36 * 60 { return "Day" }
            if span <= 8 * 24 * 60 { return "Week" }
            return "Month"
        }
        switch kind.lowercased() {
        case "five_hour", "five_hour_limit": return "Session"
        case "seven_day": return "Week"
        case "seven_day_opus": return "Week Opus"
        case "seven_day_sonnet": return "Week Sonnet"
        case "seven_day_oauth_apps": return "Week apps"
        // One vocabulary across vendors, the same rule the window rows use: a vendor calling
        // its windows primary and secondary is describing a session and a week.
        case "primary": return "Session"
        case "secondary": return "Week"
        default:
            let words = kind.replacingOccurrences(of: "_", with: " ")
            guard let first = words.first else { return kind }
            return first.uppercased() + words.dropFirst()
        }
    }

    /// The span beside the label, small: `5h`, `7d`, and nothing when the name carries none.
    static func windowSpan(_ kind: String, span: Int? = nil) -> String {
        if let span, span > 0 {
            // Minutes for the short one, days above it: "5h", "1d", "7d", "30d".
            return span <= 24 * 60 ? "\(span / 60)h" : "\(span / (24 * 60))d"
        }
        switch kind.lowercased() {
        case "five_hour", "five_hour_limit": return "5h"
        case "seven_day", "seven_day_opus", "seven_day_sonnet", "seven_day_oauth_apps": return "7d"
        default: return ""
        }
    }

    /// Minutes until a vendor's reset stamp, and zero when it did not publish one: a window
    /// with no reset is drawn without a countdown rather than with a made-up one.
    /// Minutes to the next boundary of a rolling window.
    ///
    /// A vendor stamp in the past describes the window that already ended. Adding the window's
    /// own span until the boundary is ahead gives the countdown the current window really has.
    static func rollForward(_ stamp: String?, span: Int?, from now: Date) -> Double {
        guard let stamp, !stamp.isEmpty, var date = isoDate(stamp) else { return 0 }
        if let span, span > 0 {
            let step = Double(span) * 60
            // A bounded loop: a stamp decades old would otherwise spin, and two thousand
            // windows is already more history than a five hour window has.
            var turns = 0
            while date <= now, turns < 2_000 {
                date = date.addingTimeInterval(step)
                turns += 1
            }
        }
        return max(0, date.timeIntervalSince(now) / 60)
    }

    private static func isoDate(_ stamp: String) -> Date? {
        let formatter = ISO8601DateFormatter()
        formatter.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        if let date = formatter.date(from: stamp) { return date }
        formatter.formatOptions = [.withInternetDateTime]
        return formatter.date(from: stamp)
    }

    static func minutesUntil(_ stamp: String?, from now: Date) -> Double {
        guard let stamp, !stamp.isEmpty, let date = isoDate(stamp) else { return 0 }
        return max(0, date.timeIntervalSince(now) / 60)
    }

    /// One vendor, under either of its names. A `custom` connection has no reader and gets
    /// nothing back, which is what puts its row in the "no plan" state rather than the
    /// "could not read" one.
    static func planFamily(_ provider: String) -> String {
        switch provider.lowercased() {
        case "anthropic", "claude", "claude-code", "claude_code":
            return "claude"
        case "openai", "codex", "chatgpt":
            return "codex"
        case "google", "gemini":
            return "gemini"
        case "github", "copilot", "github-copilot":
            return "copilot"
        default:
            return provider.lowercased()
        }
    }

    /// A vendor's sentence without the vendor's own tag on it.
    ///
    /// Readers prefix their errors with the reader's name, and a nested failure can arrive
    /// tagged twice ("claude: claude: the pooled login expired"). The row already names the
    /// connection in its first column, so the tag is the one part of the sentence that carries
    /// no information there.
    static func readablePlanError(_ error: String, provider: String) -> String {
        var text = error.trimmingCharacters(in: .whitespacesAndNewlines)
        let tags = Set([Self.planFamily(provider), provider.lowercased()]).filter { !$0.isEmpty }
        var changed = true
        while changed {
            changed = false
            for tag in tags where text.lowercased().hasPrefix(tag + ": ") {
                text = String(text.dropFirst(tag.count + 2))
                    .trimmingCharacters(in: .whitespacesAndNewlines)
                changed = true
            }
        }
        return text
    }

    func setProviderFilter(_ provider: String, on: Bool) {
        if on { selectedProviders.insert(provider) } else { selectedProviders.remove(provider) }
    }

    /// Search runs over the id **and** the provider, because the catalogue is keyed by
    /// both: "bedrock" should find every Bedrock model, and "opus" should find the Opus
    /// ones, without the user knowing which field either lives in.
    ///
    /// Terms are ANDed rather than matched as one substring, so "claude opus" works even
    /// though no single string contains it — the id reads `aws-bedrock/claude-opus-4-5`,
    /// with a separator between the words.
    /// The catalogue's own copy of the trace view's source split: the two lists filter
    /// independently, because narrowing the 95-row catalogue to the models a plan covers is
    /// a different question from narrowing a week of traffic.
    var catalogueKindFilter: TrafficKind?

    /// A model's traffic in the selected range, keyed by the model name the ledger
    /// recorded. The ledger names a request `provider/model`; a catalogue entry is a
    /// model id, so the last path component is what joins them.
    private var usageByModelName: [String: ModelLine] {
        var out: [String: ModelLine] = [:]
        for line in models {
            if let name = line.model.split(separator: "/").last {
                out[String(name).lowercased()] = line
            }
            // A provider that names the model plainly ("gpt-4o-mini") still matches.
            out[line.model.lowercased()] = line
        }
        return out
    }

    /// The catalogue, plus every model the ledger has seen that it does not list.
    ///
    /// Without a provider key there is no catalogue to fetch, but there is still a ledger:
    /// the models you actually called are the more useful list, and they should not be
    /// hidden behind "No catalogue" when their traffic is sitting in the file.
    private var catalogueWithTraffic: [CatalogueLine] {
        var known = Set(catalogue.map { $0.shortName.lowercased() })
        var out = catalogue
        for line in models {
            let name = line.model.split(separator: "/").last.map(String.init) ?? line.model
            guard !known.contains(name.lowercased()) else { continue }
            known.insert(name.lowercased())
            out.append(
                CatalogueLine(
                    id: line.model,
                    provider: line.provider,
                    supportsVision: false,
                    supportsThinking: false,
                    contextLength: nil,
                    isFree: false,
                    isDisabled: false
                )
            )
        }
        return out
    }

    /// The traffic behind a catalogue row, or nil when the model was never called. Nil is
    /// not zero: "no requests" and "a request with nothing in it" are different rows.
    func traffic(for line: CatalogueLine) -> ModelLine? {
        let key = line.shortName.lowercased()
        return usageByModelName[key]
    }

    var catalogueRows: [CatalogueLine] {
        // Derived per render, and there are three or four renders per layout: the filter, the
        // sort and the search were five milliseconds each, four times, on a page whose whole
        // job is to be a list.
        catalogueRowsMemo.read(ledgerVersion, catalogueFilterKey) {
            catalogueRowsUncached
        }
    }

    /// Everything the catalogue list is narrowed by, in one string.
    private var catalogueFilterKey: String {
        "\(visionOnly)|\(selectedProviders.sorted().joined(separator: ","))|\(catalogueKindFilter?.rawValue ?? "-")|\(catalogueQuery)"
    }

    private var catalogueRowsUncached: [CatalogueLine] {
        var out = catalogueWithTraffic
        if visionOnly { out = out.filter(\.supportsVision) }
        if !selectedProviders.isEmpty {
            out = out.filter { selectedProviders.contains($0.provider) }
        }
        if let catalogueKindFilter {
            out = out.filter { line in
                let connection = providers.first { $0.provider == line.provider }
                let onPlan = connection?.isSubscription ?? false
                return onPlan == (catalogueKindFilter == .subscription)
            }
        }

        // Models with traffic first, most-used at the top: this page now answers "what am
        // I actually spending on", and an alphabetical 95-row catalogue buries the three
        // rows that matter. Ties and traffic-free models keep the catalogue's own order.
        let trafficByName = usageByModelName
        out.sort { lhs, rhs in
            let left = trafficByName[lhs.shortName.lowercased()]?.requests ?? 0
            let right = trafficByName[rhs.shortName.lowercased()]?.requests ?? 0
            if left != right { return left > right }
            return false
        }

        let terms = catalogueQuery
            .lowercased()
            .split(whereSeparator: { $0 == " " || $0 == "/" || $0 == "-" })
            .map(String.init)
        guard !terms.isEmpty else { return out }

        return out.filter { line in
            let haystack = "\(line.id) \(line.provider)".lowercased()
            return terms.allSatisfy { haystack.contains($0) }
        }
    }

    /// Highest single bucket, used to scale the stacked bars. Floored at 1 so an
    /// all-empty window doesn't divide by zero.
    /// The plotted maximum — rounded **up** to a readable value.
    ///
    // MARK: Trace filters

    /// Narrowing the trace view to one model or one provider.
    ///
    /// Client-side by necessity: the API's range query accepts `range` and `agent_name`
    /// and nothing else, so there is no server-side filter to ask for. Everything here is
    /// therefore derived from data that already covers the whole window — the series
    /// segments, which carry tokens, requests and cost per model per bucket — rather than
    /// from `activity`, which is only the most recent rows and would make a filtered total
    /// disagree with an unfiltered one for the same window.
    var modelFilter: String?
    var providerFilter: String?

    /// Subscriptions against usage-based keys.
    ///
    /// The axis the Providers page is already filed by, and the one that decides how a
    /// request was paid for: a plan you own versus a bill you are opening. Read from the
    /// connection list, so a provider connected as a subscription is classified by the
    /// same fact the Providers page shows, and a namespace with no connection at all is
    /// excluded from both — its kind is unknown, and guessing would put traffic in the
    /// wrong bucket.
    enum TrafficKind: String, CaseIterable, Identifiable {
        case subscription
        case usage

        var id: String { rawValue }

        var label: String {
            switch self {
            case .subscription: "Subscriptions"
            case .usage: "Usage-based"
            }
        }
    }

    var kindFilter: TrafficKind?

    var isFiltering: Bool {
        modelFilter != nil || providerFilter != nil || kindFilter != nil
    }

    /// A provider is the namespace in front of a model id (`openai/gpt-4o-mini`), which is
    /// how the API names them and how `ModelLine.provider` already reads them.
    func matchesFilter(_ model: String) -> Bool {
        if let modelFilter, model != modelFilter { return false }
        let namespace = model.split(separator: "/").first.map(String.init) ?? model
        if let providerFilter, namespace != providerFilter { return false }
        if let kindFilter {
            // Every request is either on a plan or on a meter, and a namespace with no
            // subscription connection is the meter: the card is billed per token for it.
            // Treating "no connection" as unknown would have made the two halves of the
            // filter not add up to the whole window, which reads as a bug in the filter.
            let onPlan = providers.first { $0.provider == namespace }?.isSubscription ?? false
            if onPlan != (kindFilter == .subscription) { return false }
        }
        return true
    }

    /// The choices are built from the window's own series, so the menu can never offer a
    /// model that is not in the chart.
    var modelFilterOptions: [String] {
        var seen = Set<String>()
        var out: [String] = []
        for bucket in series {
            for segment in bucket.segments where !seen.contains(segment.model) && segment.requests > 0 {
                seen.insert(segment.model)
                out.append(segment.model)
            }
        }
        return out.sorted()
    }

    var providerFilterOptions: [String] {
        let namespaces = modelFilterOptions.compactMap {
            $0.split(separator: "/").first.map(String.init)
        }
        // A bare model id has no namespace to filter on, so it contributes nothing —
        // offering "" as a provider would be a menu item that selects everything.
        return Array(Set(namespaces)).sorted()
    }

    func clearFilters() {
        modelFilter = nil
        providerFilter = nil
        kindFilter = nil
    }

    var filteredSeries: [UsageStore.TraceBucket] {
        guard isFiltering else { return series }
        return series.map { bucket in
            var narrowed = bucket
            narrowed.segments = bucket.segments.filter { matchesFilter($0.model) }
            narrowed.tokens = narrowed.segments.reduce(0) { $0 + $1.tokens }
            narrowed.requests = narrowed.segments.reduce(0) { $0 + $1.requests }
            narrowed.cost = narrowed.segments.reduce(0) { $0 + $1.cost }
            return narrowed
        }
    }

    /// Substring search over the request list, by anything that identifies one request:
    /// trace id, request id, or model id.
    ///
    /// The trace id is the one a user arrives with — copied out of the collector, or read
    /// off a row — and it is only ever shown here as a prefix, so a search that could not
    /// take the full id would fail exactly when it is needed. It is matched as a substring
    /// of the full id the API returned.
    var traceQuery: String = ""

    var isSearchingTraces: Bool {
        !traceQuery.trimmingCharacters(in: .whitespaces).isEmpty
    }

    private var traceTerms: [String] {
        traceQuery
            .lowercased()
            .split(whereSeparator: { $0 == " " || $0 == "\t" })
            .map(String.init)
    }

    var filteredActivity: [ActivityLine] {
        var out = activity
        if isFiltering { out = out.filter { matchesFilter($0.model) } }
        guard isSearchingTraces else { return out }
        let terms = traceTerms
        return out.filter { line in
            let haystack = [line.traceId ?? "", line.requestId ?? "", line.model]
                .joined(separator: " ")
                .lowercased()
            return terms.allSatisfy(haystack.contains)
        }
    }

    /// The strip's numbers for what is currently shown.
    ///
    /// While filtering, the input/output split is *not* available: the series carries one
    /// token figure per model, and the only per-call split lives in `activity`, which does
    /// not cover the window. The strip therefore drops those two columns rather than
    /// printing a zero or a number it cannot stand behind.
    var filteredTotals: Totals {
        guard isFiltering else { return totals }
        let buckets = filteredSeries
        var narrowed = Totals()
        narrowed.tokens = buckets.reduce(0) { $0 + $1.tokens }
        narrowed.requests = buckets.reduce(0) { $0 + $1.requests }
        narrowed.cost = buckets.reduce(0) { $0 + $1.cost }
        return narrowed
    }

    /// Peak for what the chart is drawing: a narrowed chart uses its own axis instead of
    /// one scaled to models it no longer shows.
    var filteredSeriesPeak: Double {
        isFiltering ? roundedPeak(filteredSeries) : seriesPeak
    }

    /// The axis uses this rather than the raw peak so the top gridline lands on a round
    /// number and bars do not touch the ceiling. With a raw peak of 38 the axis read 38
    /// and the tallest bar was flush against the border, which looks clipped; the
    /// reference rounds to 40 and leaves headroom.
    var seriesPeak: Double { roundedPeak(series) }

    private func roundedPeak(_ buckets: [TraceBucket]) -> Double {
        let raw = max(buckets.map(\.tokens).max() ?? 0, 1)
        guard raw > 1 else { return 1 }

        // The top label is divided into quarters, so the peak must be divisible by 4
        // or the intermediate labels come out irrational (141 → 38 / 75 / 112). Round
        // the *quarter* to a nice number instead and multiply back out: 38 becomes
        // 10 × 4 = 40, which is exactly the reference's axis, and 141 becomes 40 × 4 =
        // 160 with labels at 40 / 80 / 120.
        let quarter = raw / 4
        let magnitude = pow(10, floor(log10(quarter)))
        let normalised = quarter / magnitude
        // One/two/five plus a few intermediates: enough resolution that a peak is not
        // rounded up by half again, coarse enough that the labels stay readable.
        let ladder: [Double] = [1, 1.25, 1.5, 2, 2.5, 3, 4, 5, 6, 8, 10]
        let step = ladder.first { normalised <= $0 + 0.0001 } ?? 10
        return step * magnitude * 4
    }

    /// Colour for a model, keyed to its rank across the whole window so a model
    /// keeps its colour instead of changing per bucket.
    ///
    /// Falls back to a hash of the name rather than to grey. The ranked list is
    /// empty until `/v1/usage/series` answers, and an older API never answers at
    /// all — either way a grey fallback made every bar look disabled. A stable
    /// hash keeps the colour attached to the model across launches too.
    func seriesColor(for model: String) -> Color {
        if let index = seriesModels.firstIndex(of: model) {
            return Passy.seriesColor(index)
        }
        var hash = 5381
        for byte in model.utf8 { hash = (hash &* 33) &+ Int(byte) }
        return Passy.seriesColor(abs(hash))
    }

    var isEmpty: Bool {
        totals.requests == 0 && models.isEmpty && activity.isEmpty
    }

    // MARK: Lifecycle

    /// The panel has no address of its own.
    ///
    /// Every read comes from the gateway this app launched, and the port is whatever the
    /// kernel gave it. Reading a saved address was the bug that made this app show another
    /// server's numbers under its own title: a port in a settings file is a wish, not a
    /// fact, and something else may be answering it.
    func configure() {
        guard attachedToGateway, client != nil else {
            phase = .idle
            return
        }
        // Already holding a fresh panel: the numbers on screen are the numbers this read
        // would return. This is the case that made every opening slow.
        guard !DataPolicy.isFresh(fastLoadedAt) else { return }
        refreshTask?.cancel()
        refreshTask = Task { await self.reload(initial: phase != .ready) }
    }

    /// The last four characters of the credential this app is holding.
    ///
    /// Only the tail: enough to tell two keys apart in a list, never enough to leak one.
    /// The gateway never returns a key's plaintext after creation, so this is the only
    /// place a card can say *which* card it is.
    private(set) var keySuffix = ""

    func apply(_ resolved: Credentials.Resolved) {
        credentialSource = resolved.source.rawValue
        keySuffix = String(resolved.apiKey.suffix(4))
        endpointLabel = resolved.baseURL.absoluteString
        client = PassyClient(baseURL: resolved.baseURL, apiKey: resolved.apiKey)
        attachedToGateway = true
        // Deliberately no read here. `apply` used to start one *and* its caller started
        // another, so every attach fetched the whole panel twice; and because the panel
        // attaches on every opening, that was two full reads per opening, for data that was
        // already on screen. Attaching is now only the address; `configure` or `attach`
        // decides whether a read is warranted.
    }

    /// Called once the key list lands: the span reader resolves its collector through
    /// `Credentials.laminar()`, which has no store to ask, so the card's id is published
    /// there instead.
    private func publishCardIdentity() {
        Credentials.activeCardId = selfKeyId
    }

    // MARK: Refresh

    func refresh() async {
        isRefreshing = true
        defer { isRefreshing = false }
        await reload(initial: false)
    }

    /// Re-read after the window changed.
    ///
    /// Goes through the spinner: this is a user-initiated load, so the refresh
    /// control turning is the confirmation that the tap registered.
    private func loadRange() async {
        isRefreshing = true
        defer { isRefreshing = false }
        // Fast tier only. Changing the window changes what the ledger is asked for; it cannot
        // change the model catalogue, the key list or the provider list, so re-reading those
        // on every chip press was work that could not produce a different answer.
        await reload(initial: false, tier: .fast)
    }

    /// Never blanks a populated view: a failed background poll leaves the last
    /// good numbers on screen and only updates the status line.
    func refreshQuietly() async {
        guard phase == .ready else {
            await refresh()
            return
        }
        await reload(initial: false)
    }

    /// Which half of the gateway a reload asks for.
    ///
    /// The split is by how often the answer can change, not by which page wants it. The
    /// ledger, the vendor's quota windows and the trace series move whenever a request is
    /// made; the model catalogue, the key list, the provider list and the export settings
    /// move when somebody signs in or adds a connection. Reading both on the same timer
    /// meant re-fetching 457 models every minute to learn that nothing had changed.
    enum LoadTier {
        /// The ledger and the vendor windows.
        case fast
        /// Catalogues and settings.
        case slow
        /// Both, on a cold start.
        case all
    }

    /// The longest span `windowMinutes` can name, in days. The wide read asks for exactly the
    /// longest window the page can draw, so it is not a guess at how much history is enough.
    /// The widest window a vendor reports that the ledger can answer with its own rows.
    ///
    /// Thirty days, not seven: a monthly allowance is a window like the others, and cutting the
    /// ledger at a week left a month-long row drawing its first seven days as if they were the
    /// whole period. The read is one request for the same page of rows the log already asks for.
    static let windowLedgerRange = "30d"

    /// How many rows one read asks for. A page, not a sample: above it the answer says how
    /// many rows the range holds, and the list says which of the two it is drawing.
    static let activityPage = 2000

    private struct FastPayload {
        var usage: PassyClient.Usage
        var spend: PassyClient.Usage?
        var activity: PassyClient.Activity
        var windowLedger: PassyClient.Activity?
        var limits: [PassyClient.ProviderLimit]?
        var plan: [PassyClient.PlanProvider]?
        var series: PassyClient.Series?
        var spans: [PassyClient.LocalSpan]
    }

    private struct SlowPayload {
        var models: [PassyClient.Model]
        var keys: [PassyClient.KeyRow]?
        var providers: [PassyClient.ProviderRow]?
        var export: PassyClient.TraceExport?
    }

    /// When each tier last answered, so an opening can draw what it has.
    ///
    /// Separate stamps on purpose: a page that opens ten minutes after a fast-only poll
    /// should not treat the catalogue it loaded an hour ago as current.
    private var fastLoadedAt: Date?
    private var slowLoadedAt: Date?

    /// Monotonic counter, bumped by every load. A response is only allowed to touch the
    /// panel if the load that asked for it is still the newest one.
    ///
    /// Without this, changing the range raced: the old load was already in flight, the new
    /// one started beside it, and whichever answered *last* wrote its numbers. Clicking 7
    /// then 30 could leave the panel showing a week's totals under a "Last 30 days" label —
    /// the control looked broken because it was silently being undone.
    private var loadGeneration = 0

    private func reload(initial: Bool, tier: LoadTier = .all) async {
        guard let client else { return }
        // What this call actually asked for. A slow read that lands does not make the ledger
        // fresh, and a fast one does not refresh the catalogue; each stamp is set only by the
        // tier that owns it, which is what lets the next page opening skip one and not the
        // other.
        let asksFast = tier == .fast || tier == .all
        let asksSlow = tier == .slow || tier == .all
        guard asksFast || asksSlow else { return }

        loadGeneration &+= 1
        let generation = loadGeneration

        if initial, phase != .ready { phase = .loading }
        if initial { isRefreshing = true }
        defer { if initial { isRefreshing = false } }

        do {
            let window = apiWindow

            // The ledger and everything that moves with it. These are the reads whose answer
            // can differ between two openings of the panel a minute apart.
            let fast: FastPayload?
            if asksFast {
                async let usageTask = client.usage(window: window)
                // The ring's own read: complete, over all time, cut by day on this side so
                // changing the chip is instant and exact.
                async let spendTask = client.usage(window: .last("all"))
                async let activityTask = client.activity(window: window, limit: Self.activityPage)
                // The same endpoint over the span the plan windows ask about. A failure keeps
                // the last good one rather than emptying every week row.
                async let windowLedgerTask = client.activity(
                    window: .last(Self.windowLedgerRange), limit: Self.activityPage
                )
                async let limitsTask = client.limits()
                async let planTask = client.planWindows()
                async let seriesTask = client.series(window: window, buckets: 10)
                async let spansTask = client.localSpans()
                // Only the first two can fail the load. The rest are additive: a gateway
                // without the route predates the surface it feeds, and that must never take
                // the ledger down with it.
                let usage = try await usageTask
                let activity = try await activityTask
                fast = FastPayload(
                    usage: usage,
                    spend: try? await spendTask,
                    activity: activity,
                    windowLedger: try? await windowLedgerTask,
                    limits: try? await limitsTask,
                    plan: try? await planTask,
                    series: try? await seriesTask,
                    spans: (try? await spansTask) ?? []
                )
            } else {
                fast = nil
            }

            // Catalogues and settings. Fetched beside the fast reads rather than after them,
            // so a cold start is one round trip wide, not two.
            let slow: SlowPayload?
            if asksSlow {
                async let modelsTask = client.models()
                async let keysTask = client.keys()
                async let providersTask = client.providers()
                async let exportTask = client.traceExport()
                slow = SlowPayload(
                    models: (try? await modelsTask) ?? [],
                    keys: try? await keysTask,
                    providers: try? await providersTask,
                    export: try? await exportTask
                )
            } else {
                slow = nil
            }

            guard generation == loadGeneration else { return }

            if let fast {
                apply(usage: fast.usage)
                if let spend = fast.spend { spendByKey = spend.byKey ?? [] }
                apply(activity: fast.activity.data)
                if let wide = fast.windowLedger { windowLedger = Self.lines(from: wide.data) }
                activityTotal = fast.activity.total ?? fast.activity.data.count
                cachedRows = []
                if !fast.spans.isEmpty {
                    spans = Dictionary(fast.spans.map { ($0.traceId, $0) }, uniquingKeysWith: { _, last in last })
                }
                if let limits = fast.limits {
                    providerLimits = Dictionary(
                        limits.map { ($0.provider.lowercased(), $0) },
                        uniquingKeysWith: { _, latest in latest }
                    )
                }
                // A failed plan read keeps the last good one: an empty map here would drop
                // every row's state back to "nothing known", which reads as "all fine".
                //
                // The gateway answers the plan from its cache and reads the vendors behind
                // it, so the first poll of a launch is legitimately empty. Empty is "not
                // reported yet", not "there are no limits": the plan on disk is the last
                // thing a vendor said, and it stands until one says otherwise.
                if let plan = fast.plan, !plan.isEmpty {
                    planProviders = Dictionary(
                        plan.map { ($0.provider.lowercased(), $0) },
                        uniquingKeysWith: { _, latest in latest }
                    )
                }
                if let series = fast.series {
                    apply(series: series)
                    seriesUnavailable = false
                } else {
                    // Keep whatever was last drawn; only flag that the newest load failed.
                    seriesUnavailable = true
                }
                fastLoadedAt = Date()
                // Every list the pages derive from this read is now out of date.
                ledgerChanged()
            }

            if let slow {
                apply(models: slow.models)
                // Keep the last good list if this fetch failed; an empty Keys tab
                // would read as "you have no keys", which is worse than stale.
                if let keys = slow.keys {
                    apply(keys: keys)
                    // Awaited, not fired: the card page decides where to read a trace from
                    // based on this, and a snapshot that raced it would photograph "unknown"
                    // over a gateway that answered.
                    await loadKeyTraces()
                }
                if let providers = slow.providers { self.providers = providers }
                if let logins = try? await client.subscriptionLogins() {
                    subscriptionLogins = logins
                }
                if let export = slow.export {
                    traceExport = export.data
                    traceExportPresets = export.presets ?? [:]
                }
                slowLoadedAt = Date()
                ledgerChanged()
            }

            lastUpdated = Date()
            phase = .ready
            saveCache()
        } catch {
            // A superseded load has nothing to say about the current one.
            guard generation == loadGeneration else { return }
            // A failed poll keeps whatever we already had; only a cold start
            // shows the failure, so a network blip never erases the panel.
            if case .ready = phase {
                return
            }
            phase = .failed(error.localizedDescription)
        }
    }

    // MARK: Mapping

    /// The window the numbers describe, as the page's chip asks for it.
    ///
    /// The chip on the Usage page and the window the gateway was asked for used to be two
    /// separate facts: the chip was a display enum, the fetch used a rolling preset that
    /// nothing updated, so "All time" printed a day's totals. A chip is a request now.
    ///
    /// Calendar chips are sent as explicit days, because "this week" is a pair of dates and
    /// not a number of hours back from now. All time is the one chip with no dates at all.
    var apiWindow: PassyClient.Window {
        windowOverride ?? Self.window(for: usageRange)
    }

    static func window(for range: UsageRange, now: Date = Date(), calendar: Calendar = .current) -> PassyClient.Window {
        guard let days = range.days(now: now, calendar: calendar), !days.isEmpty else {
            return .last("all")
        }
        let formatter = DateFormatter()
        formatter.calendar = Calendar(identifier: .gregorian)
        formatter.locale = Locale(identifier: "en_US_POSIX")
        formatter.dateFormat = "yyyy-MM-dd"
        // Half-open, so the last day is the whole day: a chip reading "13" means all of it.
        let start = days.first ?? now
        let end = Self.calendarDayAfter(days.last ?? now, calendar: calendar)
        return PassyClient.Window(
            preset: "all",
            from: formatter.string(from: start),
            to: formatter.string(from: end)
        )
    }

    private static func calendarDayAfter(_ day: Date, calendar: Calendar) -> Date {
        calendar.date(byAdding: .day, value: 1, to: calendar.startOfDay(for: day)) ?? day
    }

    /// The chip the pages are showing, kept across launches.
    ///
    /// One value for both pages: the Usage page's log and the Utility page's ring answer the
    /// same question about the same ledger, and two persisted chips meant the page that was
    /// opened second was reading a window nobody had chosen.
    var usageRange: UsageRange {
        get { usageRangeValue }
        set {
            guard usageRangeValue != newValue else { return }
            usageRangeValue = newValue
            newValue.remember()
            Task { await loadRange() }
        }
    }
    private var usageRangeValue: UsageRange = UsageRange.stored() ?? .last7Days

    /// "Nov 1 to Nov 13" when the calendar set one, the preset's own words otherwise.
    var windowLabel: String {
        if let windowOverrideLabel { return windowOverrideLabel }
        guard let customFrom, let customTo, customTo >= customFrom else { return usageRange.rawValue }
        let formatter = DateFormatter()
        formatter.dateFormat = "MMM d"
        return "\(formatter.string(from: customFrom)) to \(formatter.string(from: customTo))"
    }

    /// Whether a calendar range is in force, so the chips can show it.
    var hasCustomRange: Bool { customFrom != nil && customTo != nil }

    func setCustomRange(from: Date, to: Date) {
        customFrom = min(from, to)
        customTo = max(from, to)
    }

    func clearCustomRange() {
        customFrom = nil
        customTo = nil
    }

    private func apply(usage: PassyClient.Usage) {
        totals = Totals(
            tokens: usage.summary.totalTokens,
            inputTokens: usage.summary.inputTokens,
            outputTokens: usage.summary.outputTokens,
            requests: usage.summary.requests,
            cost: usage.summary.cost,
            listCost: usage.summary.listCost
        )
        // Sorted by spend, because the subtitle reports share of spend. Sorting by
        // tokens made the percentages read 21%, 38%, 35% down the list — a column
        // that looks like a bug even though every value is correct.
        models = usage.byModel.map {
            ModelLine(
                model: $0.model, tokens: $0.tokens, requests: $0.requests,
                cost: $0.cost, share: $0.sharePct,
                input: $0.input ?? 0, cacheRead: $0.cacheRead ?? 0,
                cacheWrite: $0.cacheWrite ?? 0, output: $0.output ?? 0
            )
        }
        .sorted { $0.cost > $1.cost }
        daily = usage.byDay.map(\.tokens)
        days = usage.byDay.map {
            DayLine(day: $0.day, tokens: $0.tokens, requests: $0.requests, cost: $0.cost)
        }
    }

    private func apply(activity rows: [PassyClient.Activity.Row]) {
        activity = Self.lines(from: rows)
    }

    /// The wire rows as the page's lines. Shared so the ranged list and the wide one cannot
    /// disagree about what a row says.
    static func lines(from rows: [PassyClient.Activity.Row]) -> [ActivityLine] {
        let iso = ISO8601DateFormatter()
        iso.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        let loose = ISO8601DateFormatter()

        return rows.map { row in
            ActivityLine(
                id: row.id,
                at: iso.date(from: row.createdAt) ?? loose.date(from: row.createdAt) ?? Date(),
                model: row.model,
                tokensIn: row.inputTokens,
                tokensOut: row.outputTokens,
                cost: row.cost,
                isSpillover: row.isSpillover ?? false,
                kind: row.type,
                requestId: row.requestId,
                cacheRead: row.cacheRead ?? 0,
                cacheWrite: row.cacheWrite ?? 0,
                keyId: row.keyId,
                traceId: row.traceId
            )
        }
    }

    private func apply(keys rows: [PassyClient.KeyRow]) {
        keys = rows.map { row in
            KeyLine(
                id: row.id, name: row.name, isActive: row.isActive,
                isSelf: row.isSelf, isChild: row.isChild, isTrial: row.isTrial,
                createdAt: row.createdAt, lastUsedAt: row.lastUsedAt,
                usageLimit: row.usageLimit, spent: row.spent,
                tokens: row.tokens, cost: row.cost, requests: row.requests
            )
        }
        // After the assignment, not before: `publishCardIdentity` asks which key is self,
        // and asking an empty list answered "none" — so the card page said "unknown"
        // until something else happened to reload.
        publishCardIdentity()
    }

    private func apply(series payload: PassyClient.Series) {
        seriesBucketLabel = payload.bucket
        seriesModels = payload.models
        series = payload.buckets.map { bucket in
            TraceBucket(
                start: bucket.start,
                label: bucket.label,
                tokens: bucket.tokens,
                requests: bucket.requests,
                cost: bucket.cost,
                segments: bucket.segments.map {
                    TraceSegment(model: $0.model, tokens: $0.tokens, requests: $0.requests, cost: $0.cost)
                }
            )
        }
    }

    private func apply(models list: [PassyClient.Model]) {
        catalogue = list.map { model in
            CatalogueLine(
                id: model.id,
                provider: model.ownedBy ?? String(model.id.split(separator: "/").first ?? "unknown"),
                supportsVision: model.supportsImage,
                supportsThinking: model.supportsThinking,
                contextLength: model.contextLength,
                isFree: model.free ?? false,
                isDisabled: model.disabled ?? false
            )
        }
        .sorted { lhs, rhs in
            // Vision first — the useful order when scanning "what can see".
            if lhs.supportsVision != rhs.supportsVision { return lhs.supportsVision }
            return lhs.id.localizedCaseInsensitiveCompare(rhs.id) == .orderedAscending
        }
    }

    // MARK: Key management

    func createKey(name: String, usageLimit: Double?, providers: [String] = []) async {
        guard let client else { return }
        isWorkingOnKey = true
        keyError = nil
        defer { isWorkingOnKey = false }
        do {
            let created = try await client.createKey(
                name: name.isEmpty ? "Untitled key" : name,
                usageLimit: usageLimit,
                providers: providers
            )
            freshToken = CreatedKey(name: created.name, token: created.token, usageLimit: created.usageLimit)
            await reload(initial: false)
        } catch {
            keyError = error.localizedDescription
        }
    }

    func setKey(_ id: String, active: Bool) async {
        guard let client else { return }
        isWorkingOnKey = true
        keyError = nil
        defer { isWorkingOnKey = false }
        do {
            _ = try await client.setKey(id, active: active)
            await reload(initial: false)
        } catch {
            keyError = error.localizedDescription
        }
    }

    func dismissFreshToken() { freshToken = nil }
    func clearKeyError() { keyError = nil }

    // MARK: Model access

    /// Flips one model for this key. The row updates from the reload rather than
    /// optimistically: a failed write that still showed "on" would be a lie about what
    /// the key can actually call.
    // MARK: Live

    /// Rows that arrived on the last tick, so the list can say which ones are new instead
    /// of silently reordering under the reader.
    private(set) var freshRowIds: Set<String> = []
    private(set) var isPolling = false
    private var liveTask: Task<Void, Never>?

    /// Poll the request list while the tracing surface is on screen.
    ///
    /// A poll rather than a socket because the gateway has no stream to subscribe to, and
    /// the whole point of this corner is that it is quicker than a dashboard: two seconds
    /// is well inside the time it takes to switch back to the terminal and look.
    ///
    /// Only the request list is refetched — the totals, the catalogue and the chart move on
    /// a slower clock than "did my call land", and pulling eight endpoints every two
    /// seconds to answer that would be rude to the gateway.
    func startLive() {
        guard liveTask == nil else { return }
        isPolling = true
        liveTask = Task { [weak self] in
            while !Task.isCancelled {
                try? await Task.sleep(for: .seconds(2))
                await self?.refreshRequests()
            }
        }
    }

    func stopLive() {
        liveTask?.cancel()
        liveTask = nil
        isPolling = false
        freshRowIds = []
    }

    private func refreshRequests() async {
        // A failed tick is not worth a banner — the next one is two seconds away, and the
        // strip's own "updated Ns ago" already turns stale if they all fail. Keeping the
        // list on screen beats replacing it with an error that will be untrue shortly.
        guard let client,
              let answer = try? await client.activity(window: apiWindow, limit: Self.activityPage)
        else { return }
        let known = Set(activity.map { $0.id })
        apply(activity: answer.data)
        activityTotal = answer.total ?? answer.data.count
        // Newest first, so anything not already known is at the top of the list.
        freshRowIds = Set(answer.data.map { $0.id }).subtracting(known)
    }

    func setModel(_ id: String, enabled: Bool) async {
        guard let client else { return }
        // One request per row at a time, enforced here rather than by disabling the
        // switch: a disabled switch swallows the second press, and "switch a model off,
        // then switch it straight back on" is exactly two presses in a row.
        guard pendingModel != id else { return }
        pendingModel = id
        modelError = nil
        defer { pendingModel = nil }

        let previous = catalogue.first(where: { $0.id == id })?.isDisabled
        // The switch moves on the press, not on the reply. The request decides whether it
        // stays there, so a slow round trip can never look like a dead control.
        if let i = catalogue.firstIndex(where: { $0.id == id }) {
            catalogue[i].isDisabled = !enabled
        }

        do {
            let result = try await client.setModel(id, enabled: enabled)
            if let i = catalogue.firstIndex(where: { $0.id == id }) {
                catalogue[i].isDisabled = !result.data.enabled
            }
            await reload(initial: false)
        } catch {
            // Put the row back where it was. A switch that stays moved after a rejected
            // request is worse than one that springs back and says why.
            if let previous, let i = catalogue.firstIndex(where: { $0.id == id }) {
                catalogue[i].isDisabled = previous
            }
            modelError = error.localizedDescription
        }
    }

    // MARK: Providers

    /// Whether any model of a provider is callable by this key.
    ///
    /// The restriction is stored per model, and a provider is a namespace of them, so the
    /// provider is "on" when at least one of its models is — a provider switched off has
    /// none, which is exactly what the bulk toggle writes.
    func providerEnabled(_ provider: String) -> Bool {
        let rows = catalogue.filter { $0.provider == provider }
        guard !rows.isEmpty else { return true }
        return rows.contains { !$0.isDisabled }
    }

    private(set) var pendingProvider: String?

    /// Switches every model a provider owns on or off for this key.
    func setProviderAccess(_ provider: String, enabled: Bool) async {
        guard let client else { return }
        guard pendingProvider != provider else { return }
        pendingProvider = provider
        modelError = nil
        defer { pendingProvider = nil }

        let previous = catalogue
            .filter { $0.provider == provider }
            .map { (id: $0.id, disabled: $0.isDisabled) }

        // The switch moves on the press; the reply decides whether it stays.
        for i in catalogue.indices where catalogue[i].provider == provider {
            catalogue[i].isDisabled = !enabled
        }

        do {
            _ = try await client.setProviderAccess(provider, enabled: enabled)
            await reload(initial: false)
        } catch {
            for row in previous {
                if let i = catalogue.firstIndex(where: { $0.id == row.id }) {
                    catalogue[i].isDisabled = row.disabled
                }
            }
            modelError = error.localizedDescription
        }
    }

    // MARK: Per-card traces

    /// Where the *self* card's spans go, as the gateway reports it. Loaded with the
    /// key list, because the answer changes which collector the trace view reads.
    private(set) var keyTraces: PassyClient.KeyTraces.Payload?
    var tracesError: String?
    private(set) var savingTraces = false

    var selfKeyId: String? { keys.first { $0.isSelf }?.id }

    func loadKeyTraces() async {
        guard let id = selfKeyId, let client else { return }
        do {
            keyTraces = try await client.keyTraces(id)
            tracesError = nil
        } catch {
            // Not fatal: an older gateway has no such route, and the panel then reads
            // spans from the saved global endpoint exactly as it did before.
            keyTraces = nil
        }
    }

    /// Saves one card's destination in both halves at once: the gateway keeps the
    /// export endpoint (its spans leave from there), the panel keeps the read key it
    /// needs to open the tree, since the gateway never hands that secret back.
    func saveKeyTraces(endpoint: String, key: String, for keyId: String) async -> Bool {
        guard let client else { return false }
        savingTraces = true
        defer { savingTraces = false }
        do {
            let trimmedURL = endpoint.trimmingCharacters(in: .whitespacesAndNewlines)
            let trimmedKey = key.trimmingCharacters(in: .whitespacesAndNewlines)
            let payload = try await client.setKeyTraces(
                keyId,
                endpoint: trimmedURL,
                headerName: "Authorization",
                headerValue: trimmedKey.isEmpty ? nil : "Bearer \(trimmedKey)"
            )
            if keyId == selfKeyId {
                keyTraces = payload
            }
            // The bearer prefix is part of the stored header, not the project key, so
            // the local copy keeps the bare key the SQL API expects.
            if !trimmedKey.isEmpty {
                Credentials.setCardTraces(
                    Credentials.CardTraces(url: trimmedURL, key: trimmedKey), for: keyId
                )
            }
            tracesError = nil
            return true
        } catch {
            tracesError = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
            return false
        }
    }

    func clearKeyTraces(for keyId: String) async {
        guard let client else { return }
        savingTraces = true
        defer { savingTraces = false }
        do {
            let payload = try await client.clearKeyTraces(keyId)
            if keyId == selfKeyId { keyTraces = payload }
            Credentials.setCardTraces(nil, for: keyId)
            tracesError = nil
        } catch {
            tracesError = (error as? LocalizedError)?.errorDescription ?? error.localizedDescription
        }
    }

    /// The card page's own request filter. Separate from the trace view's: they narrow
    /// different lists, and one following the other would make both harder to trust.
    var cardProviderFilter: String?

    var cardProviderOptions: [String] {
        Array(Set(activity.map { $0.provider })).sorted()
    }

    var cardRequests: [ActivityLine] {
        guard let cardProviderFilter else { return activity }
        return activity.filter { $0.provider == cardProviderFilter }
    }

    /// Stores an upstream credential. The gateway encrypts it and never returns it,
    /// so there is no token to show afterwards — only the masked tail it echoes.
    func addProvider(
        provider: String, token: String, name: String?, baseURL: String?,
        kind: String?
    ) async -> PassyClient.StoredProvider.Payload? {
        guard let client else { return nil }
        isWorkingOnProvider = true
        providerError = nil
        defer { isWorkingOnProvider = false }
        do {
            let stored = try await client.addProvider(
                PassyClient.NewProvider(
                    provider: provider.trimmingCharacters(in: .whitespacesAndNewlines).lowercased(),
                    token: token.trimmingCharacters(in: .whitespacesAndNewlines),
                    name: name?.isEmpty == true ? nil : name,
                    baseUrl: baseURL?.isEmpty == true ? nil : baseURL,
                    kind: kind
                )
            )
            await reload(initial: false)
            return stored
        } catch {
            providerError = error.localizedDescription
            return nil
        }
    }

    /// Uses the subscription login this machine already has.
    ///
    /// The panel never sees a token here: the gateway reads the CLI's credential file. What
    /// comes back is whose plan it is and when the token turns over, which is what the row
    /// should say.
    func connectSubscription(_ slug: String) async {
        guard let client else { return }
        do {
            _ = try await client.importSubscription(provider: slug)
            providerError = nil
            await reload(initial: false)
        } catch {
            providerError = error.localizedDescription
        }
    }

    /// Connects a plan, opening its CLI's sign-in when this Mac has never signed in — or when
    /// `another` asks for a different account on a plan that is already connected.
    ///
    /// The gateway decides which case it is: with a credential it imports it, without one it
    /// starts the CLI's own browser flow and waits. The panel does neither, so the button
    /// means the same thing either way and says what it will do.
    func signIn(_ slug: String, another: Bool = false) async {
        guard let client else { return }
        if Self.deviceSignInProviders.contains(slug) {
            await beginDeviceSignIn(slug)
            return
        }
        if Self.browserSignInProviders.contains(slug) {
            await beginBrowserSignIn(slug)
            return
        }
        signInProvider = slug
        defer { signInProvider = nil }
        do {
            switch try await client.beginLogin(provider: slug, another: another) {
            case .imported:
                providerError = nil
                await reload(initial: false)
            case let .browser(start):
                // The gateway opened a consent page instead of finding a login. Watch it
                // here too, so this page and Connections behave the same way.
                browserSignIn = PendingBrowserSignIn(
                    provider: slug,
                    session: start.session,
                    authorizeURL: start.authorizeURL,
                    interval: TimeInterval(max(start.interval ?? 2, 2)),
                    message: nil
                )
                if let url = URL(string: start.authorizeURL) {
                    NSWorkspace.shared.open(url)
                }
                pollBrowserSignIn(session: start.session, interval: 2)
            case .device:
                // The gateway answered with a code instead of a consent page. This page already
                // knows how to draw one, so hand it over rather than inventing a second flow.
                signInProvider = nil
                await beginDeviceSignIn(slug)
            }
        } catch {
            providerError = error.localizedDescription
        }
    }

    // MARK: Device sign-in

    /// A sign-in the panel drives itself: the provider shows a code, the person types it
    /// somewhere, and this process polls until the gateway says the connection exists.
    ///
    /// It lives in the store rather than in one row's view state because a pending code is
    /// something the whole page should show — navigating to another tab must not silently
    /// abandon a sign-in that is still running.
    struct PendingDeviceSignIn: Equatable {
        var provider: String
        var session: String
        var userCode: String
        var verifyURL: String
        var completeURL: String?
        var interval: TimeInterval
        var message: String?
    }

    private(set) var deviceSignIn: PendingDeviceSignIn?
    /// Cancels the poll loop when the person closes the row or starts another sign-in.
    private var devicePollTask: Task<Void, Never>?

    /// The providers whose sign-in this app runs itself, mirroring the gateway's
    /// `deviceKindFor`. Kept here so the row can draw the code before the first poll.
    static let deviceSignInProviders: Set<String> = ["copilot", "xai", "moonshot", "meta"]

    func beginDeviceSignIn(_ slug: String) async {
        guard let client else { return }
        cancelDeviceSignIn()
        signInProvider = slug
        do {
            let started = try await client.startDeviceSignIn(provider: slug)
            deviceSignIn = PendingDeviceSignIn(
                provider: slug,
                session: started.session,
                userCode: started.userCode,
                verifyURL: started.verifyURL,
                completeURL: started.completeURL,
                interval: TimeInterval(max(started.interval, 5)),
                message: nil
            )
            if let url = URL(string: started.completeURL ?? started.verifyURL) {
                NSWorkspace.shared.open(url)
            }
            pollDeviceSignIn(session: started.session, interval: TimeInterval(max(started.interval, 5)))
        } catch {
            signInProvider = nil
            providerError = error.localizedDescription
        }
    }

    private func pollDeviceSignIn(session: String, interval: TimeInterval) {
        devicePollTask = Task { [weak self] in
            guard let self else { return }
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: UInt64(interval * 1_000_000_000))
                if Task.isCancelled { return }
                guard let client = self.client else { return }
                do {
                    let poll = try await client.pollDeviceSignIn(session: session)
                    switch poll.status {
                    case "done":
                        self.deviceSignIn = nil
                        self.signInProvider = nil
                        self.providerError = nil
                        await self.reload(initial: false)
                        return
                    case "error":
                        self.deviceSignIn?.message = poll.message ?? "The sign-in stopped."
                        self.signInProvider = nil
                        return
                    default:
                        continue
                    }
                } catch {
                    // A dropped poll is not a failure: the person may still be typing, and
                    // the gateway's own deadline is what ends this.
                    continue
                }
            }
        }
    }

    /// A browser sign-in in progress. Same lifecycle as a device code, without the code:
    /// the person is looking at a consent page the app opened for them.
    struct PendingBrowserSignIn: Equatable {
        var provider: String
        var session: String
        var authorizeURL: String
        var interval: TimeInterval
        var message: String?
    }

    private(set) var browserSignIn: PendingBrowserSignIn?
    private var browserPollTask: Task<Void, Never>?

    /// Providers whose only door is a consent page, mirroring the gateway's `browserKindFor`.
    static let browserSignInProviders: Set<String> = ["antigravity"]

    func beginBrowserSignIn(_ slug: String) async {
        guard let client else { return }
        cancelBrowserSignIn()
        signInProvider = slug
        do {
            let started = try await client.startBrowserSignIn(provider: slug)
            browserSignIn = PendingBrowserSignIn(
                provider: slug,
                session: started.session,
                authorizeURL: started.authorizeURL,
                interval: TimeInterval(max(started.interval ?? 2, 2)),
                message: nil
            )
            if let url = URL(string: started.authorizeURL) {
                NSWorkspace.shared.open(url)
            }
            pollBrowserSignIn(session: started.session, interval: TimeInterval(max(started.interval ?? 2, 2)))
        } catch {
            signInProvider = nil
            providerError = error.localizedDescription
        }
    }

    private func pollBrowserSignIn(session: String, interval: TimeInterval) {
        browserPollTask = Task { [weak self] in
            guard let self else { return }
            while !Task.isCancelled {
                try? await Task.sleep(nanoseconds: UInt64(interval * 1_000_000_000))
                if Task.isCancelled { return }
                guard let client = self.client else { return }
                do {
                    let poll = try await client.pollBrowserSignIn(session: session)
                    switch poll.status {
                    case "done":
                        self.browserSignIn = nil
                        self.signInProvider = nil
                        self.providerError = nil
                        await self.reload(initial: false)
                        return
                    case "error":
                        self.browserSignIn?.message = poll.message ?? "The sign-in stopped."
                        self.signInProvider = nil
                        return
                    default:
                        continue
                    }
                } catch {
                    // A dropped poll is not a failure: the gateway's own deadline is what
                    // ends this, and the person may still be on the consent page.
                    continue
                }
            }
        }
    }

    func cancelBrowserSignIn() {
        browserPollTask?.cancel()
        browserPollTask = nil
        if let pending = browserSignIn {
            Task { try? await client?.cancelBrowserSignIn(session: pending.session) }
        }
        browserSignIn = nil
        signInProvider = nil
    }

    func cancelDeviceSignIn() {
        devicePollTask?.cancel()
        devicePollTask = nil
        if let pending = deviceSignIn {
            Task { try? await client?.cancelDeviceSignIn(session: pending.session) }
        }
        deviceSignIn = nil
        signInProvider = nil
    }

    func renameProvider(_ id: String, name: String) async {
        guard let client else { return }
        let trimmed = name.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !trimmed.isEmpty else { return }
        do {
            try await client.renameProvider(id, name: trimmed)
            providerError = nil
            await reload(initial: false)
        } catch {
            providerError = error.localizedDescription
        }
    }

    func setProvider(_ id: String, active: Bool) async {
        guard let client else { return }
        isWorkingOnProvider = true
        providerError = nil
        defer { isWorkingOnProvider = false }
        do {
            _ = try await client.setProvider(id, active: active)
            await reload(initial: false)
        } catch {
            providerError = error.localizedDescription
        }
    }

    func removeProvider(_ id: String) async {
        guard let client else { return }
        isWorkingOnProvider = true
        providerError = nil
        defer { isWorkingOnProvider = false }
        do {
            try await client.removeProvider(id)
            await reload(initial: false)
        } catch {
            providerError = error.localizedDescription
        }
    }

    // MARK: Trace export

    func saveTraceExport(
        endpoint: String, headerName: String, headerValue: String, enabled: Bool
    ) async {
        guard let client else { return }
        isWorkingOnExport = true
        exportError = nil
        defer { isWorkingOnExport = false }
        do {
            let saved = try await client.saveTraceExport(
                PassyClient.NewTraceExport(
                    endpoint: endpoint.trimmingCharacters(in: .whitespacesAndNewlines),
                    headerName: headerName.isEmpty ? "Authorization" : headerName,
                    headerValue: headerValue.trimmingCharacters(in: .whitespacesAndNewlines),
                    enabled: enabled
                )
            )
            traceExport = saved.data
            if let presets = saved.presets { traceExportPresets = presets }
        } catch {
            exportError = error.localizedDescription
        }
    }

    /// Sends one synthetic span and reports whether the collector accepted it. The
    /// point is to fail here rather than silently drop every real trace afterwards.
    func testTraceExport() async -> PassyClient.TestExport.Payload? {
        guard let client else { return nil }
        isWorkingOnExport = true
        exportError = nil
        defer { isWorkingOnExport = false }
        do {
            return try await client.testTraceExport()
        } catch {
            exportError = error.localizedDescription
            return nil
        }
    }

    func removeTraceExport() async {
        guard let client else { return }
        isWorkingOnExport = true
        exportError = nil
        defer { isWorkingOnExport = false }
        do {
            try await client.removeTraceExport()
            traceExport = nil
        } catch {
            exportError = error.localizedDescription
        }
    }

    // MARK: Setup

    /// Follow the gateway this app is running, whatever port it ended up on.
    ///
    /// The panel used to resolve its address from the config file, which meant that if
    /// something else already owned the configured port, every number on screen came from
    /// *that* server — silently, and looking exactly like this app's own data. Binding is
    /// the child's business: it reports the port it got, and the reads go there.
    func attach(toGateway url: URL, key: String = "") async {
        // No "already there" shortcut: the address can match while the read before it
        // failed — the same port was dead a moment ago — and a guard keyed on the string
        // would leave the panel failed with a working gateway behind it.
        //
        // The gateway's own key rides along. It is what keeps the model list readable when
        // the owner turns the unauthenticated list off: the panel is not an agent asking
        // without a key, it is the machine's own window onto its own gateway.
        let sameEndpoint = endpointLabel == url.absoluteString
            && keySuffix == String(key.suffix(4))
        apply(.init(baseURL: url, apiKey: key, source: .gateway))
        // The panel attaches every time it opens, because the port is the child's business
        // and could have changed under a restart. What it must not do is read again on that
        // account: an unchanged endpoint holding fresh data has nothing to learn.
        guard !(sameEndpoint && DataPolicy.isFresh(fastLoadedAt)) else { return }
        await reload(initial: phase != .ready)
    }

    func adopt(baseURL: URL, key: String) async {
        let candidate = PassyClient(baseURL: baseURL, apiKey: key)
        do {
            try await candidate.probe()
            Credentials.save(baseURL: baseURL, apiKey: key)
            apply(.init(baseURL: baseURL, apiKey: key, source: .config))
            // `apply` no longer reads, so adopting a new address asks for it here.
            await reload(initial: phase != .ready)
        } catch {
            phase = .failed(error.localizedDescription)
        }
    }
}

/// Windows the trace view can show.
///
/// Four, not seven: these are the spans you actually narrow to while reading a chart —
/// today, the last few days, this week, this month. `24h` is what `1d` used to be
/// called in the API and remains accepted there, but the label users see is a count of
/// days.
enum TraceRange: String, CaseIterable, Identifiable {
    case oneDay = "1d"
    case threeDays = "3d"
    case oneWeek = "7d"
    case fifteenDays = "15d"
    case oneMonth = "30d"
    /// Calendar-shaped presets, offered beside the rolling windows: "this month" is a
    /// different question from "the last 30 days", and answering it with 30 days was the
    /// reason the range control only ever moved in one direction.
    case today = "today"
    case thisMonth = "month"
    case sixMonths = "6m"
    case allTime = "all"

    var id: String { rawValue }

    /// The ones the picker offers, in the order a person thinks about time.
    static var presets: [TraceRange] {
        [.today, .oneWeek, .oneMonth, .thisMonth, .sixMonths, .allTime]
    }

    /// Query value for `/v1/usage` and `/v1/usage/series`.
    var api: String { rawValue }

    /// What the header button says.
    ///
    /// Words, not numerals. "1" beside a chevron was a number with no unit — it read as a
    /// count of something rather than as a window of time, and the one case a person looks
    /// at most often is not "one day", it is "today".
    var shortLabel: String {
        switch self {
        case .oneDay, .today: "Today"
        case .threeDays: "3 days"
        case .oneWeek: "7 days"
        case .fifteenDays: "15 days"
        case .oneMonth: "30 days"
        case .thisMonth: "This month"
        case .sixMonths: "6 months"
        case .allTime: "All time"
        }
    }

    /// How many days the axis should draw. A calendar preset counts back to its own start
    /// so the strip lines up with the label instead of always showing thirty columns.
    var axisDays: Int {
        switch self {
        case .today, .oneDay:
            return 1
        case .threeDays:
            return 3
        case .oneWeek:
            return 7
        case .fifteenDays:
            return 15
        case .oneMonth:
            return 30
        case .thisMonth:
            let now = Date()
            let calendar = Calendar.current
            return max(1, calendar.component(.day, from: now))
        case .sixMonths:
            return 182
        case .allTime:
            return 90
        }
    }

    /// Spoken form for the tooltip and accessibility label.
    var label: String {
        switch self {
        case .oneDay: "Last day"
        case .threeDays: "Last 3 days"
        case .oneWeek: "Last 7 days"
        case .fifteenDays: "Last 15 days"
        case .oneMonth: "Last 30 days"
        case .today: "Today"
        case .thisMonth: "This month"
        case .sixMonths: "Last 6 months"
        case .allTime: "All time"
        }
    }
}
