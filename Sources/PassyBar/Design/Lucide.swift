import AppKit
import SwiftUI

/// The reference's icons, drawn from the reference's geometry.
///
/// The design draws its chrome with lucide: a pie for Utility, columns for Usage, a grid for
/// Models, a shelf for Connections, a card for Cards, a gear for Settings, and a circular arrow
/// for refresh. The panel drew SF Symbols in their place, which is a different drawing: SF's
/// pie has one slice, its gear has a different tooth count, and its "library" is a stack of
/// books where lucide draws a shelf. Beside the reference the chrome read as approximate, which
/// is exactly what the icons are there not to do.
///
/// Geometry is copied from the installed lucide package (ISC): 24 by 24 user units, stroked
/// rather than filled, round caps and joins, no fill. Stroke width is a parameter because the
/// reference asks for 2.1 on the nav, 2.2 on refresh and 2.4 on the search glyph, and a shared
/// 2 would make the same set look like three weights.
enum LucideIcon: String, CaseIterable, Sendable {
    case arrowUpRight = "arrow-up-right"
    case batteryFull = "battery-full"
    case chartColumn = "chart-column"
    case chartPie = "chart-pie"
    case check = "check"
    case chevronDown = "chevron-down"
    case chevronRight = "chevron-right"
    case clipboard = "clipboard"
    case copy = "copy"
    case creditCard = "credit-card"
    case download = "download"
    case droplet = "droplet"
    case github = "github"
    case eye = "eye"
    case eyeClosed = "eye-closed"
    case eyeOff = "eye-off"
    case keyRound = "key-round"
    case layoutGrid = "layout-grid"
    case library = "library"
    case link = "link"
    case loaderCircle = "loader-circle"
    case messageSquare = "message-square"
    case moon = "moon"
    case plus = "plus"
    case refreshCw = "refresh-cw"
    case rocket = "rocket"
    case rotateCcw = "rotate-ccw"
    case search = "search"
    case settings = "settings"
    case slidersHorizontal = "sliders-horizontal"
    case sun = "sun"
    case terminal = "terminal"
    case trash = "trash"
    case wifi = "wifi"
    case x = "x"
}

extension LucideIcon {
    /// The reference's icon for a name the panel already uses.
    ///
    /// The panel described its chrome with SF Symbol names before the reference's drawings
    /// were available here, and there are two dozen of those call sites. Mapping the names is
    /// what lets every one of them draw the reference's set without being rewritten, and it
    /// keeps the mapping in one table instead of scattered through the pages.
    ///
    /// Names with no reference counterpart return nil and keep drawing their SF Symbol: a
    /// guessed lucide icon for "wand.and.stars" would be a different picture under the same
    /// meaning, which is worse than a symbol that merely is not from this family.
    init?(systemName: String) {
        switch systemName {
        // Navigation: the design's six tabs.
        case "chart.pie", "chart.pie.fill": self = .chartPie
        case "chart.bar", "chart.bar.fill": self = .chartColumn
        case "square.grid.2x2", "square.grid.2x2.fill": self = .layoutGrid
        case "books.vertical", "books.vertical.fill": self = .library
        case "creditcard", "creditcard.fill": self = .creditCard
        case "gearshape", "gearshape.fill": self = .settings
        // Chrome.
        case "arrow.clockwise": self = .refreshCw
        case "magnifyingglass": self = .search
        case "chevron.down": self = .chevronDown
        case "chevron.right": self = .chevronRight
        case "checkmark": self = .check
        case "plus": self = .plus
        case "xmark": self = .x
        case "moon", "moon.fill": self = .moon
        case "sun.max", "sun.max.fill": self = .sun
        case "drop", "drop.fill": self = .droplet
        case "github": self = .github
        case "arrow.up.right": self = .arrowUpRight
        case "arrow.counterclockwise": self = .rotateCcw
        case "key", "key.fill": self = .keyRound
        case "bubble.left": self = .messageSquare
        // A clipboard rather than two stacked squares: the page's copy buttons sit beside
        // a URL, where the squares read as "duplicate this row" and the board reads as
        // "put this on it".
        case "eye": self = .eye
        case "eye.fill", "eye.slash": self = .eyeClosed
        // The reference's copy: two sheets, which is what its cards and settings both draw.
        case "doc.on.doc": self = .copy
        case "link": self = .link
        case "square.and.arrow.down": self = .download
        case "trash": self = .trash
        case "bolt.horizontal": self = .batteryFull
        default: return nil
        }
    }
}

/// One lucide icon at `size` points, in the ambient foreground style.
struct LucideGlyph: View {
    var icon: LucideIcon
    var size: CGFloat = 17
    var stroke: CGFloat = 2

    var body: some View {
        LucideShape(icon: icon, size: size)
            // The geometry is scaled from its 24 unit box, so the stroke has to be scaled
            // with it: a 2 unit stroke on a 13pt glyph is 1.1pt, not 2pt, and drawing the
            // heavier one is what makes a small icon look like a filled blob.
            .stroke(
                style: StrokeStyle(
                    lineWidth: stroke * size / 24,
                    lineCap: .round,
                    lineJoin: .round
                )
            )
            .frame(width: size, height: size)
            .accessibilityHidden(true)
    }
}

extension LucideIcon {
    /// A template image for AppKit surfaces such as the menubar's right-click menu. AppKit
    /// recolours a template to the menu's appearance and highlight, and the geometry is the
    /// same one the panel draws, so a menu icon and a page icon are one drawing.
    @MainActor
    func menuImage(size: CGFloat = 14, stroke: CGFloat = 2) -> NSImage {
        let image = NSImage(size: NSSize(width: size, height: size), flipped: false) { _ in
            guard let context = NSGraphicsContext.current?.cgContext else { return false }
            // Lucide's box is y-down and NSImage is y-up, so turn the path over before
            // drawing it: an upside-down refresh arrow reads as a different icon.
            context.translateBy(x: 0, y: size)
            context.scaleBy(x: 1, y: -1)
            context.addPath(LucideGeometry.path(for: self, scale: size / 24).cgPath)
            context.setLineWidth(stroke * size / 24)
            context.setLineCap(.round)
            context.setLineJoin(.round)
            context.setStrokeColor(NSColor.black.cgColor)
            context.strokePath()
            return true
        }
        image.isTemplate = true
        return image
    }
}

/// The geometry for one icon in a box of `size`, so a Shape can hand SwiftUI a Path and let
/// it stroke, animate and tint the result like any other shape.
private struct LucideShape: Shape {
    var icon: LucideIcon
    var size: CGFloat

    func path(in rect: CGRect) -> Path {
        LucideGeometry.path(for: icon, scale: size / 24)
    }
}

/// The geometry, built once per icon and scaled by the caller.
enum LucideGeometry {
    static func path(for icon: LucideIcon, scale: CGFloat = 1) -> Path {
        var path = Path()
        for primitive in primitives[icon] ?? [] {
            primitive.apply(to: &path, scale: scale)
        }
        return path
    }

    enum Primitive {
        case line(x1: CGFloat, y1: CGFloat, x2: CGFloat, y2: CGFloat)
        case rect(x: CGFloat, y: CGFloat, width: CGFloat, height: CGFloat, rx: CGFloat)
        case circle(cx: CGFloat, cy: CGFloat, r: CGFloat)
        case path(String)
        case points([CGPoint])

        func apply(to path: inout Path, scale: CGFloat) {
            switch self {
            case let .line(x1, y1, x2, y2):
                path.move(to: CGPoint(x: x1 * scale, y: y1 * scale))
                path.addLine(to: CGPoint(x: x2 * scale, y: y2 * scale))
            case let .rect(x, y, width, height, rx):
                path.addRoundedRect(
                    in: CGRect(x: x * scale, y: y * scale, width: width * scale, height: height * scale),
                    cornerSize: CGSize(width: rx * scale, height: rx * scale)
                )
            case let .circle(cx, cy, r):
                path.addEllipse(
                    in: CGRect(
                        x: (cx - r) * scale, y: (cy - r) * scale,
                        width: 2 * r * scale, height: 2 * r * scale
                    )
                )
            case let .path(d):
                path.addPath(
                    SVGPath.path(from: d)
                        .applying(CGAffineTransform(scaleX: scale, y: scale))
                )
            case let .points(points):
                guard let first = points.first else { return }
                path.move(to: CGPoint(x: first.x * scale, y: first.y * scale))
                for point in points.dropFirst() {
                    path.addLine(to: CGPoint(x: point.x * scale, y: point.y * scale))
                }
            }
        }
    }

    static let primitives: [LucideIcon: [Primitive]] = [
        .arrowUpRight: [
            .path("M7 7h10v10"),
            .path("M7 17 17 7"),
        ],
        .batteryFull: [
            .path("M10 10v4"),
            .path("M14 10v4"),
            .path("M22 14v-4"),
            .path("M6 10v4"),
            .rect(x: 2, y: 6, width: 16, height: 12, rx: 2),
        ],
        .chartColumn: [
            .path("M3 3v16a2 2 0 0 0 2 2h16"),
            .path("M18 17V9"),
            .path("M13 17V5"),
            .path("M8 17v-3"),
        ],
        .chartPie: [
            .path("M21 12c.552 0 1.005-0.449.95-0.998a10 10 0 0 0-8.953-8.951c-0.55-0.055-0.998.398-0.998.95v8a1 1 0 0 0 1 1z"),
            .path("M21.21 15.89A10 10 0 1 1 8 2.83"),
        ],
        .check: [
            .path("M20 6 9 17l-5-5"),
        ],
        .chevronDown: [
            .path("m6 9 6 6 6-6"),
        ],
        .chevronRight: [
            .path("m9 18 6-6-6-6"),
        ],
        .clipboard: [
            .rect(x: 8, y: 2, width: 8, height: 4, rx: 1),
            .path("M16 4h2a2 2 0 0 1 2 2v14a2 2 0 0 1-2 2H6a2 2 0 0 1-2-2V6a2 2 0 0 1 2-2h2"),
        ],
        .copy: [
            .rect(x: 8, y: 8, width: 14, height: 14, rx: 2),
            .path("M4 16c-1.1 0-2-0.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 0.9 2 2"),
        ],
        .creditCard: [
            .rect(x: 2, y: 5, width: 20, height: 14, rx: 2),
            .line(x1: 2, y1: 10, x2: 22, y2: 10),
            .path("M6 14h2"),
        ],
        .download: [
            .path("M12 15V3"),
            .path("M21 15v4a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2v-4"),
            .path("m7 10 5 5 5-5"),
        ],
        .eye: [
            .path("M2.062 12.348a1 1 0 0 1 0-.696 10.75 10.75 0 0 1 19.876 0 1 1 0 0 1 0 .696 10.75 10.75 0 0 1-19.876 0"),
            .circle(cx: 12, cy: 12, r: 3),
        ],
        .eyeClosed: [
            .path("m15 18-.722-3.25"),
            .path("M2 8a10.645 10.645 0 0 0 20 0"),
            .path("m20 15-1.726-2.05"),
            .path("m4 15 1.726-2.05"),
            .path("m9 18 .722-3.25"),
        ],
        .eyeOff: [
            .path("M10.733 5.076a10.744 10.744 0 0 1 11.205 6.575 1 1 0 0 1 0 .696 10.747 10.747 0 0 1-1.444 2.49"),
            .path("M14.084 14.158a3 3 0 0 1-4.242-4.242"),
            .path("M17.479 17.499a10.75 10.75 0 0 1-15.417-5.151 1 1 0 0 1 0-.696 10.75 10.75 0 0 1 4.446-5.143"),
            .path("m2 2 20 20"),
        ],
        .droplet: [
            .path("M12 22a7 7 0 0 0 7-7c0-2-1-3.9-3-5.5s-3.5-4-4-6.5c-0.5 2.5-2 4.9-4 6.5C6 11.1 5 13 5 15a7 7 0 0 0 7 7z"),
        ],
        .github: [
            .path("M15 22v-4a4.8 4.8 0 0 0-1-3.5c3 0 6-2 6-5.5.08-1.25-.27-2.48-1-3.5.28-1.15.28-2.35 0-3.5 0 0-1 0-3 1.5-2.64-.5-5.36-.5-8 0C6 2 5 2 5 2c-.3 1.15-.3 2.35 0 3.5A5.403 5.403 0 0 0 4 9c0 3.5 3 5.5 6 5.5-.39.49-.68 1.05-.85 1.65-.17.6-.22 1.23-.15 1.85v4"),
            .path("M9 18c-4.51 2-5-2-7-2"),
        ],
        .keyRound: [
            .path("M2.586 17.414A2 2 0 0 0 2 18.828V21a1 1 0 0 0 1 1h3a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h1a1 1 0 0 0 1-1v-1a1 1 0 0 1 1-1h.172a2 2 0 0 0 1.414-0.586l.814-0.814a6.5 6.5 0 1 0-4-4z"),
            .circle(cx: 16.5, cy: 7.5, r: 0.5),
        ],
        .layoutGrid: [
            .rect(x: 3, y: 3, width: 7, height: 7, rx: 1),
            .rect(x: 14, y: 3, width: 7, height: 7, rx: 1),
            .rect(x: 14, y: 14, width: 7, height: 7, rx: 1),
            .rect(x: 3, y: 14, width: 7, height: 7, rx: 1),
        ],
        .library: [
            .path("m16 6 4 14"),
            .path("M12 6v14"),
            .path("M8 8v12"),
            .path("M4 4v16"),
        ],
        .link: [
            .path("M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"),
            .path("M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"),
        ],
        .loaderCircle: [
            .path("M21 12a9 9 0 1 1-6.219-8.56"),
        ],
        .messageSquare: [
            .path("M22 17a2 2 0 0 1-2 2H6.828a2 2 0 0 0-1.414.586l-2.202 2.202A.71.71 0 0 1 2 21.286V5a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2z"),
        ],
        .moon: [
            .path("M20.985 12.486a9 9 0 1 1-9.473-9.472c.405-0.022.617.46.402.803a6 6 0 0 0 8.268 8.268c.344-0.215.825-0.004.803.401"),
        ],
        .plus: [
            .path("M5 12h14"),
            .path("M12 5v14"),
        ],
        .refreshCw: [
            .path("M3 12a9 9 0 0 1 9-9 9.75 9.75 0 0 1 6.74 2.74L21 8"),
            .path("M21 3v5h-5"),
            .path("M21 12a9 9 0 0 1-9 9 9.75 9.75 0 0 1-6.74-2.74L3 16"),
            .path("M8 16H3v5"),
        ],
        .rocket: [
            .path("M12 15v5s3.03-0.55 4-2c1.08-1.62 0-5 0-5"),
            .path("M4.5 16.5c-1.5 1.26-2 5-2 5s3.74-0.5 5-2c.71-0.84.7-2.13-0.09-2.91a2.18 2.18 0 0 0-2.91-0.09"),
            .path("M9 12a22 22 0 0 1 2-3.95A12.88 12.88 0 0 1 22 2c0 2.72-0.78 7.5-6 11a22.4 22.4 0 0 1-4 2z"),
            .path("M9 12H4s.55-3.03 2-4c1.62-1.08 5 0.05 5 0.05"),
        ],
        .rotateCcw: [
            .path("M3 12a9 9 0 1 0 9-9 9.75 9.75 0 0 0-6.74 2.74L3 8"),
            .path("M3 3v5h5"),
        ],
        .search: [
            .path("m21 21-4.34-4.34"),
            .circle(cx: 11, cy: 11, r: 8),
        ],
        .settings: [
            .path("M9.671 4.136a2.34 2.34 0 0 1 4.659 0 2.34 2.34 0 0 0 3.319 1.915 2.34 2.34 0 0 1 2.33 4.033 2.34 2.34 0 0 0 0 3.831 2.34 2.34 0 0 1-2.33 4.033 2.34 2.34 0 0 0-3.319 1.915 2.34 2.34 0 0 1-4.659 0 2.34 2.34 0 0 0-3.32-1.915 2.34 2.34 0 0 1-2.33-4.033 2.34 2.34 0 0 0 0-3.831A2.34 2.34 0 0 1 6.35 6.051a2.34 2.34 0 0 0 3.319-1.915"),
            .circle(cx: 12, cy: 12, r: 3),
        ],
        .slidersHorizontal: [
            .path("M10 5H3"),
            .path("M12 19H3"),
            .path("M14 3v4"),
            .path("M16 17v4"),
            .path("M21 12h-9"),
            .path("M21 19h-5"),
            .path("M21 5h-7"),
            .path("M8 10v4"),
            .path("M8 12H3"),
        ],
        .sun: [
            .circle(cx: 12, cy: 12, r: 4),
            .path("M12 2v2"),
            .path("M12 20v2"),
            .path("m4.93 4.93 1.41 1.41"),
            .path("m17.66 17.66 1.41 1.41"),
            .path("M2 12h2"),
            .path("M20 12h2"),
            .path("m6.34 17.66-1.41 1.41"),
            .path("m19.07 4.93-1.41 1.41"),
        ],
        .terminal: [
            .path("M12 19h8"),
            .path("m4 17 6-6-6-6"),
        ],
        .trash: [
            .path("M10 11v6"),
            .path("M14 11v6"),
            .path("M19 6v14a2 2 0 0 1-2 2H7a2 2 0 0 1-2-2V6"),
            .path("M3 6h18"),
            .path("M8 6V4a2 2 0 0 1 2-2h4a2 2 0 0 1 2 2v2"),
        ],
        .wifi: [
            .path("M12 20h.01"),
            .path("M2 8.82a15 15 0 0 1 20 0"),
            .path("M5 12.859a10 10 0 0 1 14 0"),
            .path("M8.5 16.429a5 5 0 0 1 7 0"),
        ],
        .x: [
            .path("M18 6 6 18"),
            .path("m6 6 12 12"),
        ],
    ]
}
