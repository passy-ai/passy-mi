import SwiftUI

/// How a quota window reads: which window, when it rolls over, and whether the pace is
/// ahead of the clock.
///
/// Shared by the provider page and the card page, which both report the same quotas at two
/// different sizes — four labelled windows in the plan's own row, one binding window in the
/// card's provider list. Two copies of "1d is next midnight, 7d is next Monday" would drift
/// the moment one of them changed.
enum LimitFormat {
    /// "5h", "day", "week", "month" — the provider's own vocabulary, shortened to what fits
    /// a 30pt leading column.
    static func windowLabel(_ key: String) -> String {
        switch key {
        case "5h": return "5h"
        case "1d": return "day"
        case "7d": return "week"
        case "30d": return "month"
        default: return key
        }
    }

    /// When the window rolls over.
    ///
    /// A 5-hour window is rolling — it has no boundary to count down to, and saying "3h"
    /// there would invent a reset that does not exist. The others are calendar windows:
    /// next midnight, next Monday, the first of next month. Weeks are ISO (Monday first),
    /// which is what coding plans mean by "weekly".
    static func resetText(_ key: String, now: Date = Date()) -> String {
        switch key {
        case "5h":
            return "rolling"
        case "1d":
            let start = Calendar.current.startOfDay(for: now)
            return countdown(
                to: Calendar.current.date(byAdding: .day, value: 1, to: start) ?? now,
                from: now
            )
        case "7d":
            var iso = Calendar(identifier: .iso8601)
            iso.timeZone = .current
            let next = iso.nextDate(
                after: now,
                matching: DateComponents(hour: 0, minute: 0, second: 0, weekday: 2),
                matchingPolicy: .nextTime
            ) ?? now
            return countdown(to: next, from: now)
        case "30d":
            let cal = Calendar.current
            let start = cal.date(from: cal.dateComponents([.year, .month], from: now)) ?? now
            let next = cal.date(byAdding: .month, value: 1, to: start) ?? now
            return countdown(to: next, from: now)
        default:
            return key
        }
    }

    /// "2d 4h", "6h", "1m" — the coarse units a provider page uses, because a reset is a
    /// deadline, not a stopwatch.
    static func countdown(to date: Date, from now: Date) -> String {
        let seconds = max(0, date.timeIntervalSince(now))
        let minutes = Int(seconds / 60)
        let days = minutes / 1440
        let hours = (minutes % 1440) / 60
        if days > 0 { return hours > 0 ? "\(days)d \(hours)h" : "\(days)d" }
        if hours > 0 { return "\(hours)h" }
        return "\(max(1, minutes))m"
    }

    /// "Limit reset credits: 2 left, next expires in 28d 2h".
    static func resetCreditsText(_ credits: PassyClient.ResetCredits) -> String {
        let count = credits.count == 1 ? "1 left" : "\(credits.count) left"
        guard let raw = credits.nextExpiresAt,
              let date = ISO8601DateFormatter().date(from: raw) else {
            return "Limit reset credits: \(count)"
        }
        return "Limit reset credits: \(count), next expires in \(countdown(to: date, from: Date()))"
    }

    /// The pace line from a provider usage page: is this window being spent faster than
    /// the clock is running out? It needs a calendar window to compare against, so a
    /// rolling 5-hour window and an uncapped provider get no verdict rather than a
    /// confident-sounding one built on nothing.
    static func paceLine(_ limit: PassyClient.ProviderLimit) -> String? {
        guard let window = limit.windows.first(where: { ($0.capTokens ?? 0) > 0 }),
              let cap = window.capTokens, cap > 0,
              let elapsed = elapsedFraction(window.key) else { return nil }

        let used = window.usedTokens / cap
        let delta = (used - elapsed) * 100
        // The window is named: with four rows above, "27% under target" alone does not
        // say which quota it is a verdict about.
        let label = windowLabel(window.key)
        if delta <= 1 {
            return "Pace: \(label), \(Int(abs(delta).rounded()))% under target, should last to reset"
        }
        return "Pace: \(label), \(Int(delta.rounded()))% over target, may run out before reset"
    }

    /// How far through its period a calendar window is, 0…1. `nil` for a rolling window.
    static func elapsedFraction(_ key: String, now: Date = Date()) -> Double? {
        let cal = Calendar.current
        let (start, end): (Date, Date)
        switch key {
        case "1d":
            start = cal.startOfDay(for: now)
            end = cal.date(byAdding: .day, value: 1, to: start) ?? now
        case "7d":
            var iso = Calendar(identifier: .iso8601)
            iso.timeZone = .current
            guard let next = iso.nextDate(
                after: now,
                matching: DateComponents(hour: 0, minute: 0, second: 0, weekday: 2),
                matchingPolicy: .nextTime
            ) else { return nil }
            end = next
            start = iso.date(byAdding: .day, value: -7, to: next) ?? now
        case "30d":
            start = cal.date(from: cal.dateComponents([.year, .month], from: now)) ?? now
            end = cal.date(byAdding: .month, value: 1, to: start) ?? now
        default:
            return nil
        }
        let total = end.timeIntervalSince(start)
        guard total > 0 else { return nil }
        return min(1, max(0, now.timeIntervalSince(start) / total))
    }

    /// The window a provider row leads with: the one that is actually capped, else the
    /// first the API listed. Ties go to the tightest period, because that is the deadline
    /// that arrives soonest.
    static func binding(_ limit: PassyClient.ProviderLimit) -> PassyClient.LimitWindow? {
        let capped = limit.windows.filter { ($0.capTokens ?? 0) > 0 }
        if let tightest = capped.min(by: { order($0.key) < order($1.key) }) { return tightest }
        return limit.windows.first
    }

    private static func order(_ key: String) -> Int {
        switch key {
        case "5h": return 0
        case "1d": return 1
        case "7d": return 2
        case "30d": return 3
        default: return 9
        }
    }

    /// One line for the card page: "12%, 3h" when the window is capped, "2.1K tok,
    /// rolling" when it is not. The provider page spells all four windows out; this is the
    /// row over them that answers "how close am I" without opening anything.
    static func compactLine(_ limit: PassyClient.ProviderLimit) -> String {
        guard let window = binding(limit) else { return "no limit" }
        guard let cap = window.capTokens, cap > 0 else {
            return "\(Format.compact(window.usedTokens)) tok, \(resetText(window.key))"
        }
        let pct = Int((window.usedTokens / cap * 100).rounded())
        return "\(pct)%, \(resetText(window.key))"
    }
}
