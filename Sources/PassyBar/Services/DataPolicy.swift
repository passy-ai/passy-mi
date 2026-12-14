import Foundation

/// How old the panel's data may be before a page asks for it again.
///
/// Every page used to re-read the gateway the moment it appeared, whether or not anything it
/// draws could possibly have changed. The panel is a popover that is opened and closed dozens
/// of times an hour, so that meant a full read on every open: twelve requests for the limits
/// page, a 457-model catalogue for the models page, and a visible pause before numbers that
/// were already on disk and already correct. The cost was paid by the reader, not by the
/// server.
///
/// Freshness is the fix, and it needs to be stated once. The panel keeps what it read and
/// draws it immediately; a page only asks again when what it holds is old enough that the
/// answer could actually differ. Between those reads the background poll keeps it current, so
/// a page open for an hour still moves without anyone touching it.
///
/// The two numbers are the two kinds of data. A ledger row lands within seconds of a request,
/// so the fast tier is what "live" means here. A model catalogue, a provider list and a card
/// list change when somebody signs in or adds a connection, which is a thing they do on
/// purpose and then look at, so re-reading them on a one-minute timer is work that cannot
/// produce a different answer.
enum DataPolicy {
    /// A page that opened this recently draws what it has and asks for nothing.
    ///
    /// Long enough to cover closing and reopening the panel, which is how the app is used;
    /// short enough that a page reopened after a coffee is not showing a stale figure.
    static let pageFresh: TimeInterval = 45

    /// Ledger, quota and plan data: what a request or a vendor window changes.
    static let fastInterval: TimeInterval = 30

    /// Catalogues and settings: what a person changes by hand, rarely.
    static let slowInterval: TimeInterval = 10 * 60

    /// Whether `lastLoaded` is recent enough to skip the read.
    ///
    /// A nil stamp is always stale: it means nothing has loaded in this launch, which is the
    /// one case where a read is the whole point.
    static func isFresh(_ lastLoaded: Date?, within interval: TimeInterval = pageFresh, now: Date = Date()) -> Bool {
        guard let lastLoaded else { return false }
        return now.timeIntervalSince(lastLoaded) < interval
    }
}
