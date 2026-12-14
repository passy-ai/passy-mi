import SwiftUI

/// Compact, tabular figures. The references lean on a proportional/mono split —
/// proportional for values, mono for metadata — and on `tabular-nums` so numbers
/// don't jitter as they update.
enum Format {

    /// 1.2K / 3.4M / 5.6B
    static func compact(_ value: Double) -> String {
        let v = abs(value)
        switch v {
        case 1_000_000_000_000...: return scaled(value, 1_000_000_000_000, "T")
        case 1_000_000_000...:     return scaled(value, 1_000_000_000, "B")
        case 1_000_000...:         return scaled(value, 1_000_000, "M")
        case 1_000...:             return scaled(value, 1_000, "K")
        default:                   return String(format: "%.0f", value)
        }
    }

    /// An axis label: the same unit as `compact`, in at most four characters.
    ///
    /// The y gutter is 26pt of a 430pt panel, and "333.3K" wraps inside it into
    /// "333." / "3K", which is not a number any more. An axis is read as an anchor for
    /// a bar's height, so the decimal is the first thing to spend when space runs out.
    static func axis(_ value: Double) -> String {
        let text = compact(value)
        guard text.count > 4, let dot = text.firstIndex(of: ".") else { return text }
        let whole = text[text.startIndex..<dot]
        let unit = text[text.index(after: dot)...].drop(while: \.isNumber)
        return String(whole) + String(unit)
    }

    /// One decimal, dropped when it is zero.
    ///
    /// "200.0K" and "200K" are the same number, and the decimal is the only thing that
    /// makes a reader stop on a figure they do not need to read: a context window is
    /// 200K, not 200.0K, and no axis label is more precise for having ".0" on it. The
    /// decimal stays where it carries something — 1.5M, 2.6K.
    private static func scaled(_ value: Double, _ divisor: Double, _ suffix: String) -> String {
        let text = String(format: "%.1f", value / divisor)
        let trimmed = text.hasSuffix(".0") ? String(text.dropLast(2)) : text
        return trimmed + suffix
    }

    /// 1,842 — grouped, no decimals.
    static func count(_ value: Double) -> String {
        let formatter = NumberFormatter()
        formatter.numberStyle = .decimal
        formatter.maximumFractionDigits = 0
        return formatter.string(from: NSNumber(value: value)) ?? "\(Int(value))"
    }

    /// $12.40 — always two decimals, so columns line up.
    static func money(_ value: Double) -> String {
        String(format: "$%.2f", value)
    }

    /// Adaptive precision.
    ///
    /// Per-request spend is routinely below a tenth of a cent, so a fixed
    /// two-decimal format renders real traffic as "$0.00" and hides the number
    /// entirely. Scale the decimals to the magnitude instead.
    static func moneyPlain(_ value: Double) -> String {
        let v = abs(value)
        if v == 0 { return "$0.00" }
        if v >= 0.01 { return String(format: "$%.2f", value) }
        if v >= 0.0001 { return String(format: "$%.4f", value) }
        if v >= 0.000001 { return String(format: "$%.6f", value) }
        return "$<0.000001"
    }

    /// 1 day / 3 days — avoids "1 days".
    static func days(_ count: Int) -> String {
        count == 1 ? "1 day" : "\(count) days"
    }

    /// Strips the vendor prefix so `commandcode/deepseek/deepseek-v4.1-flash`
    /// reads as `deepseek-v4.1-flash`. The provider is shown on its own line.
    static func shortModel(_ raw: String) -> String {
        let parts = raw.split(separator: "/")
        guard parts.count > 1 else { return raw }
        let tail = String(parts.last!)
        return tail
            .replacingOccurrences(of: "-subscription", with: "")
    }

    /// Span durations: milliseconds below a second, two decimals up to ten, one up to
    /// a minute, then m/s. The tree is 430pt wide and every row carries a duration, so
    /// the unit has to change with the magnitude or the column either loses precision
    /// or wastes width.
    static func duration(_ seconds: TimeInterval) -> String {
        guard seconds.isFinite, seconds > 0 else { return "0ms" }
        if seconds < 1 { return "\(Int((seconds * 1000).rounded()))ms" }
        if seconds < 10 { return String(format: "%.2fs", seconds) }
        if seconds < 60 { return String(format: "%.1fs", seconds) }
        let minutes = Int(seconds) / 60
        let rest = Int(seconds) % 60
        return "\(minutes)m\(rest)s"
    }

    /// "12d 12h" — a countdown in the unit a renewal is actually thought about.
    ///
    /// Not `duration`, which counts seconds because it was written for a request. Nobody
    /// reads a billing cycle in minutes, and "1038m12s" is a worse answer than "18h".
    static func countdown(_ seconds: TimeInterval) -> String {
        guard seconds.isFinite, seconds > 0 else { return "0h" }
        let total = Int(seconds)
        let days = total / 86_400
        let hours = (total % 86_400) / 3_600
        let minutes = (total % 3_600) / 60
        if days > 0 { return "\(days)d \(hours)h" }
        if hours > 0 { return "\(hours)h \(minutes)m" }
        return "\(max(1, minutes))m"
    }

    static func clock(_ date: Date) -> String {
        let formatter = DateFormatter()
        formatter.dateFormat = "HH:mm:ss"
        return formatter.string(from: date)
    }

    /// A ledger entry's own day, then its time: `16-11-2026 14:32:07`.
    ///
    /// Day first because that is the order a person reads a log in, and `DD-MM-YYYY` because
    /// that is how this panel writes every other date. A time on its own was only enough
    /// while a range was one day — a trace from last Tuesday looked like one from today.
    static func stamp(_ date: Date, seconds: Bool = true) -> String {
        let formatter = DateFormatter()
        formatter.dateFormat = seconds ? "dd-MM-yyyy HH:mm:ss" : "dd-MM-yyyy HH:mm"
        return formatter.string(from: date)
    }
}
