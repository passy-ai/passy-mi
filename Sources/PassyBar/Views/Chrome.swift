import SwiftUI

/// A full-width track with a fill inside it — every bar in the prototype is this
/// same object, so it lives in one place here too.
struct Bar: View {
    @Environment(\.passyTheme) private var theme
    var fraction: Double
    var fill: Color = Passy.green
    var height: CGFloat = Passy.barHeight

    var body: some View {
        GeometryReader { geo in
            ZStack(alignment: .leading) {
                Capsule().fill(Passy.track(theme))
                Capsule()
                    .fill(fill)
                    .frame(width: max(0, min(1, fraction)) * geo.size.width)
            }
        }
        .frame(height: height)
    }
}

/// A text action: neutral grey, pure white on hover.
///
/// Green is the status colour in this panel — connected, in use, "this app". An action
/// rendered green reads as something that *is* true rather than something you can
/// press, which is exactly how "+ New key" was being misread. Emphasis comes from
/// hover instead, which is also how a macOS toolbar item behaves.
struct TextAction: View {
    var title: String
    var tint: Color = Passy.primary
    var action: () -> Void

    @State private var hovering = false

    var body: some View {
        Button(action: action) {
            Text(title)
                .font(.system(size: 10, weight: .medium))
                .foregroundStyle(tint.opacity(hovering ? 1.0 : 0.70))
        }
        .buttonStyle(.plain)
        .onHover { hovering = $0 }
        .animation(.easeOut(duration: 0.12), value: hovering)
    }
}

/// A section's name, and what it is in a few words.
///
/// Taken from the design reference, where every group of rows is announced by a bold name
/// and a muted qualifier on one line ("Recent requests, newest first", "Subscriptions,
/// sign in, no key"). The name in ink says where you are; the hint answers the question
/// the name raises without spending a second line on it, which a 430pt panel cannot
/// afford per section.
///
/// Every tab uses this, so the three read as one document rather than three apps: same
/// weight, same size, same dim. Trailing content (a count, an action, a figure) sits at
/// the far right of the same line.
/// The tick used wherever a row is a checkbox: a 12pt rounded square that fills with a
/// checkmark when on, not a `Toggle` — a switch on a text row reads as a setting for that
/// row, and at this size the two states of a switch are a one-pixel difference in knob
/// position. Drawing only; the caller owns the hit target and the binding.
struct TickBox: View {
    @Environment(\.passyTheme) private var theme
    var on: Bool

    var body: some View {
        ZStack {
            RoundedRectangle(cornerRadius: 3.5, style: .continuous)
                .strokeBorder(on ? Passy.green.opacity(0.9) : Passy.ink(theme, 0.28), lineWidth: 1)
                .frame(width: 12, height: 12)
            if on {
                Image(systemName: "checkmark")
                    .font(.system(size: 7.5, weight: .bold))
                    .foregroundStyle(Passy.green)
            }
        }
        .frame(width: 18, height: 18)
        .animation(.easeOut(duration: 0.12), value: on)
    }
}

struct SectionHeading<Trailing: View>: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    var hint: String?
    @ViewBuilder var trailing: Trailing

    var body: some View {
        HStack(alignment: .firstTextBaseline, spacing: 6) {
            Text(title)
                .font(.system(size: 11.5, weight: .semibold))
                .foregroundStyle(Passy.ink(theme))
            if let hint, !hint.isEmpty {
                Text(hint)
                    .font(Passy.mono(9.5))
                    .foregroundStyle(Passy.muted(theme))
                    .lineLimit(1)
            }
            Spacer(minLength: 6)
            trailing
        }
    }
}

extension SectionHeading where Trailing == EmptyView {
    init(title: String, hint: String? = nil) {
        self.init(title: title, hint: hint) { EmptyView() }
    }
}

/// A labelled text field.
///
/// Extracted when the card page needed the same field the provider form uses: two
/// copies of "9pt mono label, 11pt mono value, track fill, 6pt radius" drift the moment
/// one of them is tuned, and a form is the one place a panel cannot look improvised.
///
/// A `secure` field is masked — a token is a secret being pasted, not typed, and
/// masking it keeps it off a shoulder-surfed screen while still showing its length.
struct PanelField: View {
    @Environment(\.passyTheme) private var theme
    var title: String
    @Binding var text: String
    var placeholder: String
    var secure: Bool = false

    var body: some View {
        VStack(alignment: .leading, spacing: 3) {
            Text(title)
                .font(Passy.mono(9))
                .foregroundStyle(Passy.muted(theme))
            Group {
                if secure {
                    SecureField(placeholder, text: $text)
                } else {
                    TextField(placeholder, text: $text)
                }
            }
            .textFieldStyle(.plain)
            .font(Passy.mono(11))
            .foregroundStyle(Passy.ink(theme))
            .padding(.horizontal, 7)
            .padding(.vertical, 5)
            .background {
                RoundedRectangle(cornerRadius: 6, style: .continuous)
                    .fill(Passy.track(theme))
            }
        }
    }
}

/// The surface a floating readout sits on.
///
/// Extracted because the chart's bar tooltip and the split meter's now share it: two
/// cards that mean the same thing ("here is what this shape is made of") must not drift
/// into two different rectangles.
///
/// **Opaque, not translucent.** It was 82% black, on the theory that a readout should
/// feel like it floats. What it actually did was let the numbers underneath show through
/// — the chart's own totals printed across "154 78%", which is the one thing a readout
/// cannot afford. A card over a coloured stack needs a solid surface, not more hairline.
struct HoverCardSurface: ViewModifier {
    @Environment(\.passyTheme) private var theme

    func body(content: Content) -> some View {
        content
            .background {
                RoundedRectangle(cornerRadius: 9, style: .continuous)
                    // Solid, and matched to what is behind it: on glass an opaque black
                    // readout is a rectangle torn out of the material.
                    .fill(theme == .glass ? PageStyle.solidCard(theme) : Passy.scrim(theme, 1))
                    .overlay {
                        RoundedRectangle(cornerRadius: 9, style: .continuous)
                            .strokeBorder(Passy.ink(theme, 0.12), lineWidth: 1)
                    }
            }
            .shadow(color: Passy.scrim(theme, 0.35), radius: 10, y: 4)
    }
}

extension View {
    func hoverCardSurface() -> some View { modifier(HoverCardSurface()) }
}
