import Foundation

/// Opt-in timings for the parts of a page that can be slow.
///
/// `PASSY_PERF=1` in the environment prints one line per block to the app log. Without it a
/// call is a branch on a `let`, which is why they can live in a page's body.
///
/// The reason this exists: "the panel feels slow" is not a measurement, and the last three
/// attempts to guess where a page spent its time all pointed at the wrong line. A page says
/// what it costs, or the next guess is the same guess.
enum Perf {
    static let enabled = ProcessInfo.processInfo.environment["PASSY_PERF"] == "1"

    /// Times `body` and returns what it returned. Only prints a block that took a millisecond
    /// or more, so the log stays readable on a machine that is not the slow one.
    static func time<T>(_ label: @autoclosure () -> String, _ body: () -> T) -> T {
        guard enabled else { return body() }
        let start = CFAbsoluteTimeGetCurrent()
        let value = body()
        let elapsed = (CFAbsoluteTimeGetCurrent() - start) * 1000
        if elapsed >= 1 {
            print(String(format: "perf %@ %.1fms", label(), elapsed))
        }
        return value
    }
}
