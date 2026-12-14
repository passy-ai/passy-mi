import Foundation

/// The rows the design was drawn with: the reference's own accounts, totals and trace log.
///
/// They are for captures, never for an install. A fresh app shows what the gateway reports and
/// nothing else, so the only place these appear is a `--snapshot` run, where a page with no data
/// would photograph as an empty rectangle. `--empty` asks for the empty state even there.
enum Sample {
    /// Off, always, and that is the point. It used to be on while capturing, which meant the
    /// screenshots I looked at and the screenshots anybody else looked at could disagree with
    /// the running app. A page that cannot draw itself from the gateway has a bug; it does not
    /// have a fixture.
    static let enabled = false

    /// Whether this process is a capture rather than the panel someone is using. Captures
    /// photograph the design and must not inherit what a person arranged on their own page.
    static let capturing = capturingFlag

    private static var capturingFlag: Bool {
        let args = CommandLine.arguments
        return args.contains("--snapshot") || args.contains("--capture")
    }
}
