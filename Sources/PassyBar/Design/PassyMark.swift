import AppKit
import SwiftUI

/// The app's own mark: three bars, rising.
///
/// Drawn rather than shipped as an asset so the same geometry serves two jobs — the menu
/// bar item at 18pt, where it is tinted by the system and must stay crisp on any display,
/// and the panel's "custom provider" row at 15pt, where a provider with no vendor artwork
/// of its own should still read as something rather than as a letter someone typed.
enum PassyMark {

    /// Bar heights as fractions of the mark's height, so one drawing serves every size.
    private static let heights: [CGFloat] = [5, 9, 13]
    private static let barWidth: CGFloat = 2.6
    private static let gap: CGFloat = 1.8

    /// The mark at `size`, in `colour`, on a transparent ground.
    ///
    /// `template` is for the menu bar, where AppKit tints the image itself. The panel paints
    /// its own colour instead: the same renderer-dependence that hid white vendor logos
    /// applies to anything that leans on template tinting.
    static func image(size: CGFloat, colour: NSColor? = nil) -> NSImage {
        NSImage(size: NSSize(width: size, height: size), flipped: false) { rect in
            (colour ?? .black).setFill()
            // One scale for the whole drawing, normalised to the mark's own height (13) so
            // the tallest bar fills the box. Scaling by the box instead left it sitting in
            // the middle of its own whitespace at 15pt, which next to the vendor artwork
            // read as a shrunken glyph rather than as a row mark.
            let scale = size / 13
            let totalWidth = CGFloat(heights.count) * barWidth * scale
                + CGFloat(heights.count - 1) * gap * scale
            var x = (rect.width - totalWidth) / 2
            for height in heights {
                let bar = NSRect(
                    x: x,
                    y: (rect.height - height * scale) / 2,
                    width: barWidth * scale,
                    height: height * scale
                )
                NSBezierPath(roundedRect: bar, xRadius: 1 * scale, yRadius: 1 * scale).fill()
                x += (barWidth + gap) * scale
            }
            return true
        }
    }
}

/// The mark as a view, for the panel's own rows.
struct PassyMarkView: View {
    @Environment(\.passyTheme) private var theme
    var size: CGFloat = 15

    var body: some View {
        Image(nsImage: PassyMark.image(size: size, colour: NSColor(Passy.ink(theme, 0.86))))
            .resizable()
            .interpolation(.high)
            .frame(width: size, height: size)
            .accessibilityHidden(true)
    }
}
