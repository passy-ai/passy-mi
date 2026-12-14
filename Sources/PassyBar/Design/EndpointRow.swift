import SwiftUI

/// The address an agent points at, drawn once and used everywhere it appears.
///
/// The Settings page shows it with the port editable; the flow's last page shows the same
/// string, read only. One view rather than two because the two pages are the same page seen
/// at different times: a second drawing would drift the moment either was touched, and the
/// number's plate, its 12pt type and the copy button's place at the end of the string it
/// copies are all decisions, not styling.
struct EndpointRow: View {
    @Environment(\.passyTheme) private var theme

    /// The port as text, when it can be typed in. `nil` draws the same plate as a value.
    var port: Binding<String>?
    /// The port to print when `port` is nil.
    var value: String = ""
    /// The host printed before the port. `localhost` by default, because that is what a person
    /// reads and pastes; the caller passes the dotted quad only when `::1` on this port belongs
    /// to another server, where the name would reach the wrong one.
    var host: String = "localhost"
    /// Whether this row's copy is the one that answered with a tick.
    var copied = false
    /// What the tick means, in a tooltip.
    var help: String = "Copy endpoint URL"
    /// The path after the port. The gateway's API ends in `/v1`; its span intake, one path
    /// deeper, is the same host and the same port and only differs here.
    var path: String = "/v1"
    var onCopy: () -> Void = {}

    @FocusState private var focused: Bool

    private var shown: String { port?.wrappedValue ?? value }

    private var plate: RoundedRectangle { RoundedRectangle(cornerRadius: 6) }

    var body: some View {
        HStack(spacing: 0) {
            // Verbatim: a string literal that starts with a scheme is turned into a link and
            // painted in the accent colour, which is the one thing this grey half of a URL
            // must not be.
            //
            // The host is `localhost` unless the caller passes the dotted quad, which it does
            // only when `[::1]` on this port is held by something that is not the gateway. The
            // name is what people type and paste; spelling out the IP everywhere to guard
            // against a collision that has not happened is a URL you cannot share.
            Text(verbatim: "http://\(host):")
                .foregroundStyle(PageStyle.muted(theme))

            Group {
                if let port {
                    TextField("3201", text: port)
                        .textFieldStyle(.plain)
                        .focused($focused)
                } else {
                    Text(shown)
                }
            }
            .multilineTextAlignment(.center)
            .monospacedDigit()
            .font(.system(size: 12))
            .foregroundStyle(PageStyle.ink(theme))
            // 40, not 54: four monospaced digits at 12pt are 29pt, so 54 put twelve points
            // of empty plate on each side of a four-character value.
            .frame(width: 40)
            .padding(.vertical, 3)
            .background(PageStyle.fill(theme), in: plate)
            .overlay(plate.strokeBorder(PageStyle.rule(theme), lineWidth: 1))
            .padding(.horizontal, 3)

            Text(path)
                .foregroundStyle(PageStyle.muted(theme))

            // The copy sits at the end of the string it copies, not at the card's far edge:
            // one touch, one answer.
            PageIconButton(
                symbol: copied ? "checkmark" : "doc.on.doc",
                help: copied ? "Copied" : help,
                tint: copied ? PageStyle.green(theme) : nil,
                weight: copied ? .bold : .regular
            ) {
                onCopy()
            }
            .padding(.leading, 2)
        }
        .font(.system(size: 12.5))
        .foregroundStyle(PageStyle.ink(theme))
    }
}
