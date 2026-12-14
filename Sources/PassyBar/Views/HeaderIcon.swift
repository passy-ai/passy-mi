import SwiftUI

/// One header icon button — the refresh control and every nav item.
///
/// A `View` rather than a `@ViewBuilder` helper because the refresh button needs its
/// own rotation state, and because the two kinds of button have to stay the same
/// size: they previously drifted apart (12pt semibold against 11.5pt medium)
/// precisely because each had its own copy of those numbers.
///
/// The spin is driven by a cancellable task that takes one 0.9s quarter-turn at a
/// time, rather than by `.repeatForever`. A perpetual animation keeps
/// CoreAnimation submitting frames for as long as the view is in the hierarchy,
/// whether or not anything is happening — this app idles at 0.2% CPU, and that
/// should not change because a hidden arrow is turning. The task stops the moment
/// `spinning` goes false, and the last turn completes instead of freezing the icon
/// at whatever angle it happened to reach.
struct HeaderIcon: View {
    @Environment(\.passyTheme) private var theme
    var symbol: String
    var label: String
    var selected: Bool = false
    /// A glyph that needs to be a step smaller than a nav icon to sit level with it.
    var glyph: CGFloat = 17
    /// Hover, forced on. A capture cannot move a pointer, and the hover tile is a state
    /// worth photographing: it is the preview of the selection tile.
    var previewHover: Bool = false
    /// Refresh only: rotate while true.
    var spinning: Bool = false
    var action: () -> Void

    /// Whole turns completed so far. Driving rotation from a counter rather than an
    /// absolute angle lets each revolution finish at 360° — which is 0° — so the
    /// arrow can never come to rest askew.
    @State private var turn = 0.0
    @State private var pointerInside = false

    private var hovering: Bool { pointerInside || previewHover }

    /// The reference's tile: 30pt square, 8pt radius, a 17pt glyph — and 16 on the
    /// refresh arrow, which is a whole-circular shape and reads heavier than the rest.
    private let side: CGFloat = 30
    private let glyphSize: CGFloat = 17
    private let secondsPerTurn: Double = 0.7

    var body: some View {
        Button(action: action) {
            // The reference's own nav set, at the reference's sizes and stroke weights: 17 and
            // 2.1 on the five tabs, 16 and 2.2 on the circular refresh arrow, which reads
            // heavier than the rest at the same size.
            Group {
                if let icon = LucideIcon(systemName: symbol) {
                    LucideGlyph(icon: icon, size: glyph, stroke: spinning ? 2.2 : 2.1)
                } else {
                    Image(systemName: symbol)
                        .font(.system(size: glyph, weight: .medium))
                }
            }
                // Brightness carries the state: full white when current, a step up from
                // rest under the pointer, dim otherwise.
                .foregroundStyle(
                    selected || hovering ? Passy.ink(theme, 1.0) : Passy.ink(theme, 0.52)
                )
                .rotationEffect(.degrees(turn * 360))
                .frame(width: side, height: side)
                // A tile that appears under the pointer and *stays* for the current tab,
                // so selection and hover read as the same gesture at two intensities
                // rather than as two different treatments. The hover tile is the preview
                // of the selection tile.
                .background {
                    RoundedRectangle(cornerRadius: 8, style: .continuous)
                        .fill(selected || hovering ? PageStyle.fill(theme) : .clear)
                }
                .scaleEffect(hovering && !selected ? 1.05 : 1.0)
                .contentShape(Rectangle())
        }
        .buttonStyle(.plain)
        // Both values are animated, so moving the pointer across the row is one continuous
        // motion: a tile fading up under the cursor, and the one being left fading down.
        .animation(.easeOut(duration: 0.12), value: hovering)
        .animation(.easeOut(duration: 0.14), value: selected)
        .onHover { pointerInside = $0 }
        .help(label)
        .accessibilityLabel(label)
        // `task(id:)` cancels the loop when `spinning` changes, which is what makes
        // stopping reliable — no flag to check, no observer to leak.
        .task(id: spinning) {
            if spinning {
                await spin()
            } else {
                await settle()
            }
        }
    }

    /// One turn at a time, forever, until the task is cancelled.
    ///
    /// Linear, not eased: an eased turn slows to a stop every revolution, which at 0.7s
    /// reads as a stutter rather than as a spinner. The counter still advances by whole
    /// turns, so the arrow is always heading for an upright position and can be stopped
    /// there without a backwards jump.
    private func spin() async {
        while !Task.isCancelled {
            withAnimation(.linear(duration: secondsPerTurn)) { turn += 1 }
            try? await Task.sleep(for: .milliseconds(Int(secondsPerTurn * 1000)))
        }
    }

    /// Let the turn already in flight finish, then return to upright.
    ///
    /// The model value is always a whole number of turns when the loop is cancelled,
    /// but the *animation* toward it may be only part-way through — so snapping to 0
    /// immediately would jump the arrow backwards from wherever it visually got to.
    /// Waiting one turn's worth lets it land at 360°, which is indistinguishable from
    /// 0°, and then the counter is reset with animations off.
    private func settle() async {
        guard turn > 0 else { return }
        try? await Task.sleep(for: .milliseconds(Int(secondsPerTurn * 1000)))
        guard !Task.isCancelled else { return }
        var instant = Transaction()
        instant.disablesAnimations = true
        withTransaction(instant) { turn = 0 }
    }
}
