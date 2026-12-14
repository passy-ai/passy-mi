import SwiftUI

/// Design tokens, carried over verbatim from the passy-bar prototype
/// (`app/globals.css`), which sampled them pixel-by-pixel from the references.
///
/// Keeping them as plain constants rather than Colorset assets means the whole
/// system is reviewable in one file and maps 1:1 onto the prototype.
enum Passy {

    // MARK: Colour

    /// Usage bar — comfortable. Also the "improved" delta colour in the
    /// reference, which is why it stays semantic rather than becoming a series hue.
    static let green = Color(hex: 0x22C55E)
    /// Usage bar — approaching the cap.
    static let amber = Color(hex: 0xD5AF65)
    /// The single accent used by any bar that is not a chart segment. Deliberately
    /// not a per-row colour: a list of rows each in its own hue reads as a legend
    /// you weren't given, and the model→colour mapping belongs to the chart where
    /// it is actually labelled.
    ///
    /// This is a *value* bar, not chrome, so it is ink rather than a scrim: on the
    /// light panel a white fill on a white track is invisible.
    static func bar(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color.black.opacity(0.62) : Color.white.opacity(0.55)
    }
    /// Every piece of monospace metadata.
    ///
    /// The two greys are the one place a theme cannot be a pure inversion: `0x8B8B8B`
    /// on black is a comfortable 4.6:1, and the same grey on the light panel is barely
    /// 2:1. Light mode therefore uses a dark grey rather than the mirrored one.
    static func muted(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color(hex: 0x5C5C63) : Color(hex: 0x8B8B8B)
    }
    /// Row labels, a touch brighter than metadata.
    static func label(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color(hex: 0x3E3E44) : Color(hex: 0xA8A8A8)
    }
    /// Nested card inside the popover. Translucent, not a hex: a solid fill on
    /// top of the vibrant panel reads as a hole punched through the glass. Slightly
    /// darker than before to match the reference's near-black cards.
    static let card = Color.black.opacity(0.30)
    /// Card edge. The reference frames every card with a 1px rule rather than a
    /// shadow, which is what keeps it crisp on a dark surface.
    static func cardEdge(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color.black.opacity(0.10) : Color.white.opacity(0.09)
    }
    /// Progress-bar track — offset from the surface so bars still sit "in" a groove.
    static func track(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color.black.opacity(0.10) : Color.black.opacity(0.28)
    }
    /// Filter chips.
    static func chip(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color.black.opacity(0.05) : Color.white.opacity(0.075)
    }

    /// Categorical ramp for stacked series.
    ///
    /// Leads with the violet → blue pair from the reference chart, because that
    /// pairing is the clearest thing in it: two hues, high chroma, unmistakably
    /// "data" against a near-black surface. The rest extend the same family so an
    /// eight-model window still separates, but they stay in the same tonal range
    /// rather than turning into a rainbow.
    ///
    /// Kept separate from `green`/`amber`, which are semantic here — "healthy" and
    /// "approaching a cap" — since reusing those for arbitrary models would imply
    /// meaning that isn't there.
    static let series: [Color] = [
        Color(hex: 0x8B5CF6),  // violet  (reference bar 1)
        Color(hex: 0x3B82F6),  // blue    (reference bar 2)
        Color(hex: 0x2DD4BF),  // teal
        Color(hex: 0xEC4899),  // pink
        Color(hex: 0x6366F1),  // indigo
        Color(hex: 0x22D3EE),  // cyan
        Color(hex: 0xD946EF),  // fuchsia
        Color(hex: 0x94A3B8),  // slate
    ]

    /// Input and output, for the split meter only.
    ///
    /// Fixed, not drawn from `series` above: those hues mean "which model", and a model
    /// taking the blue would make the same colour mean two things in one panel. These two
    /// mean what they say on every row and in every window, so they are their own pair.
    ///
    /// A shade darker in light mode. At 500 both sit around 2.4:1 on the light panel —
    /// under the 3:1 floor for a graphic that carries meaning — while on the dark panel
    /// the same shade clears it comfortably. So light takes 600 and dark takes 500 rather
    /// than one value that is too pale in one theme or too heavy in the other.
    ///
    /// Note these two are near-identical in luminance (~1.05:1). They separate by hue,
    /// which is fine for blue against red but means the meter must never be the only
    /// carrier of the split: the numbers above it say which is which, the 2pt seam marks
    /// the boundary, and the tooltip names both.
    static func inputTint(_ theme: Theme? = nil) -> Color {
        Color(hex: isLight(theme) ? 0x2563EB : 0x3B82F6)
    }
    static func outputTint(_ theme: Theme? = nil) -> Color {
        Color(hex: isLight(theme) ? 0xDC2626 : 0xEF4444)
    }

    /// Stable colour for a model: keyed by its position in the ranked list, so a
    /// model keeps its colour as new buckets arrive instead of shifting.
    static func seriesColor(_ index: Int) -> Color {
        series[index % series.count]
    }

    // MARK: Appearance
    //
    // A theme is a *brightness inversion*, not a second palette: dark mode draws light
    // ink on a dark scrim, light mode dark ink on a light one. Everything that was
    // `white.opacity(n)` as foreground becomes `ink.opacity(n)`, and everything that was
    // `black.opacity(n)` as a surface becomes `scrim.opacity(n)`. Keeping those two
    // families as single tokens is what makes the switch a one-line change per site
    // instead of a second design.

    /// Three appearances, not two.
    ///
    /// `dark` and `glass` both draw white ink, but `dark` covers the desktop with an
    /// opaque surface and `glass` lets the wallpaper through the popover material.
    /// They were one mode until it became clear that "dark" over a bright desktop is
    /// not dark: it is a translucent sheet with white text on it. Legibility wants the
    /// opaque one, the material is worth keeping for its own sake, so both exist and
    /// the button cycles through them.
    enum Theme: String, CaseIterable, Identifiable {
        case dark, glass, light
        var id: String { rawValue }
        var label: String {
            switch self {
            case .dark: "Dark"
            case .glass: "Glass"
            case .light: "Light"
            }
        }
        /// The appearance a click leads to. Used for the tooltip and the cycle order, not
        /// for the glyph: the switch draws the mode the panel is *in*.
        var next: Theme {
            switch self {
            case .dark: .glass
            case .glass: .light
            case .light: .dark
            }
        }
    }

    /// Read from the environment by every colour accessor, so a view redraws when it
    /// changes without threading a parameter through 40 call sites.
    static func isLight(_ theme: Theme?) -> Bool { theme == .light }

    /// Foreground ink. Replaces `Color.white` for text, icons and hairlines.
    static func ink(_ theme: Theme?, _ alpha: Double = 1) -> Color {
        isLight(theme) ? Color.black.opacity(alpha) : Color.white.opacity(alpha)
    }

    /// Backdrop wash. Replaces `Color.black.opacity(n)` for scrims, tracks and cards.
    static func scrim(_ theme: Theme?, _ alpha: Double) -> Color {
        isLight(theme) ? Color.white.opacity(alpha) : Color.black.opacity(alpha)
    }

    static let primary = Color.white
    static func hairline(_ theme: Theme? = nil) -> Color {
        isLight(theme) ? Color.black.opacity(0.12) : Color.white.opacity(0.10)
    }

    /// The panel is a vertical gradient: opaque black at the top fading out at
    /// the bottom, so the desktop shows through behind the segmented control.
    static func panel(_ theme: Theme?) -> LinearGradient {
        let base: Color = isLight(theme) ? .white : .black
        return LinearGradient(
            stops: [
                .init(color: base.opacity(0.97), location: 0.0),
                .init(color: base.opacity(0.94), location: 0.45),
                .init(color: base.opacity(0.86), location: 0.78),
                .init(color: base.opacity(0.68), location: 1.0),
            ],
            startPoint: .top,
            endPoint: .bottom
        )
    }

    // MARK: Metrics

    static let panelRadius: CGFloat = 20
    static let contentPadding: CGFloat = 20
    static let barHeight: CGFloat = 6
    /// The prototype is 430pt wide (ref 1); 340 squeezed the 104pt identity
    /// column into the numbers. Trimmed a little since: at 412 every column still fits, and
    /// the popover stops being the widest thing on a 13-inch screen.
    static let panelWidth: CGFloat = 412

    // MARK: Type

    /// Proportional for headings, provider names and metric values.
    static func heading(_ size: CGFloat, _ weight: Font.Weight = .semibold) -> Font {
        .system(size: size, weight: weight)
    }

    /// Monospace for every piece of technical metadata.
    static func mono(_ size: CGFloat, _ weight: Font.Weight = .regular) -> Font {
        .system(size: size, weight: weight, design: .monospaced)
    }
}

extension Color {
    init(hex: UInt32, alpha: Double = 1) {
        self.init(
            .sRGB,
            red: Double((hex >> 16) & 0xFF) / 255,
            green: Double((hex >> 8) & 0xFF) / 255,
            blue: Double(hex & 0xFF) / 255,
            opacity: alpha
        )
    }
}
