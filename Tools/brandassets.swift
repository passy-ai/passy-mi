// Brand assets for the Passy mark.
//
// The mark is drawn, not shipped: `Sources/PassyBar/Design/PassyMark.swift` is the geometry
// the menu bar uses, and this script is that same drawing exported to files. One geometry,
// so a bar that moves in the app moves here too.
//
//   swift Tools/brandassets.swift
//
// Writes SVG, PDF and PNG (1x/2x at menu-bar sizes, plus the usual icon sizes) into
// `brand assets/`.

import AppKit
import CoreGraphics
import Foundation

// MARK: - The drawing, copied from PassyMark.swift

/// Bar heights as fractions of the mark's height; the tallest bar is the mark's height.
let heights: [CGFloat] = [5, 9, 13]
let barWidth: CGFloat = 2.6
let gap: CGFloat = 1.8
let corner: CGFloat = 1

/// Total width of the mark at unit scale (height 13).
var unitWidth: CGFloat {
    CGFloat(heights.count) * barWidth + CGFloat(heights.count - 1) * gap
}

let unit: CGFloat = 13

/// Bars in a box `size` points square, tallest filling the height and the group centred —
/// the same placement the menu bar gets.
func bars(in size: CGFloat) -> [CGRect] {
    let scale = size / unit
    let total = unitWidth * scale
    var x = (size - total) / 2
    var rects: [CGRect] = []
    for height in heights {
        rects.append(CGRect(
            x: x,
            y: (size - height * scale) / 2,
            width: barWidth * scale,
            height: height * scale
        ))
        x += (barWidth + gap) * scale
    }
    return rects
}

// MARK: - Raster output

/// A square PNG of the mark at `size` pixels, in `colour`, on a transparent ground.
func png(size: Int, colour: NSColor) -> Data {
    let rep = NSBitmapImageRep(
        bitmapDataPlanes: nil,
        pixelsWide: size, pixelsHigh: size,
        bitsPerSample: 8, samplesPerPixel: 4,
        hasAlpha: true, isPlanar: false,
        colorSpaceName: .deviceRGB,
        bytesPerRow: 0, bitsPerPixel: 0
    )!
    rep.size = NSSize(width: size, height: size)

    NSGraphicsContext.saveGraphicsState()
    let context = NSGraphicsContext(bitmapImageRep: rep)!
    NSGraphicsContext.current = context
    context.cgContext.setShouldAntialias(true)
    colour.setFill()
    let scale = CGFloat(size) / unit
    for rect in bars(in: CGFloat(size)) {
        let path = CGPath(
            roundedRect: rect,
            cornerWidth: corner * scale,
            cornerHeight: corner * scale,
            transform: nil
        )
        let shape = NSBezierPath(cgPath: path)
        shape.fill()
    }
    context.flushGraphics()
    NSGraphicsContext.restoreGraphicsState()
    return rep.representation(using: .png, properties: [:])!
}

// MARK: - Vector output

/// The mark as SVG. `fill` is `currentColor` when the file should inherit the surrounding
/// text colour, which is what a README or a website wants.
func svg(fill: String) -> String {
    let scale: CGFloat = 1
    var shapes: [String] = []
    for rect in bars(in: unit * scale) {
        // SVG's y axis points down; the bars are vertically centred, so the flip is a
        // no-op for the group but the coordinates still have to be expressed in SVG space.
        let y = unit - rect.maxY
        shapes.append(String(
            format: #"  <rect x="%.3f" y="%.3f" width="%.3f" height="%.3f" rx="%.3f"/>"#,
            rect.minX, y, rect.width, rect.height, corner * scale
        ))
    }
    return """
    <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 \(fmt(unit)) \(fmt(unit))" \
    width="\(fmt(unit))" height="\(fmt(unit))" fill="\(fill)" role="img" \
    aria-label="Passy">
      <title>Passy</title>
    \(shapes.joined(separator: "\n"))
    </svg>

    """
}

/// The mark as SVG with no side padding: the bars' own bounding box, 11.4 by 13.
func tightSVG(fill: String) -> String {
    var shapes: [String] = []
    var x: CGFloat = 0
    for height in heights {
        shapes.append(String(
            format: #"  <rect x="%.3f" y="%.3f" width="%.3f" height="%.3f" rx="%.3f"/>"#,
            x, (unit - height) / 2, barWidth, height, corner
        ))
        x += barWidth + gap
    }
    return """
    <svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 \(fmt(unitWidth)) \(fmt(unit))" \
    width="\(fmt(unitWidth))" height="\(fmt(unit))" fill="\(fill)" role="img" \
    aria-label="Passy">
      <title>Passy</title>
    \(shapes.joined(separator: "\n"))
    </svg>

    """
}

/// The mark as PDF, one page, in the mark's own coordinates.
func pdf(colour: NSColor) -> Data {
    let data = NSMutableData()
    var mediaBox = CGRect(x: 0, y: 0, width: unit, height: unit)
    let consumer = CGDataConsumer(data: data as CFMutableData)!
    let context = CGContext(consumer: consumer, mediaBox: &mediaBox, nil)!
    context.beginPDFPage(nil)
    context.setFillColor(colour.usingColorSpace(.deviceRGB)!.cgColor)
    for rect in bars(in: unit) {
        context.addPath(CGPath(
            roundedRect: rect,
            cornerWidth: corner, cornerHeight: corner, transform: nil
        ))
        context.fillPath()
    }
    context.endPDFPage()
    context.closePDF()
    return data as Data
}

func fmt(_ value: CGFloat) -> String {
    String(format: "%.3f", value).replacingOccurrences(of: #"\.?0+$"#, with: "", options: .regularExpression)
}

// MARK: - Write it out

let root = URL(fileURLWithPath: FileManager.default.currentDirectoryPath)
    .appendingPathComponent("brand assets")

func folder(_ path: String) throws -> URL {
    let url = root.appendingPathComponent(path)
    try FileManager.default.createDirectory(at: url, withIntermediateDirectories: true)
    return url
}

func write(_ data: Data, _ path: String) throws {
    let url = root.appendingPathComponent(path)
    try FileManager.default.createDirectory(
        at: url.deletingLastPathComponent(), withIntermediateDirectories: true
    )
    try data.write(to: url)
    print("  \(path)  \(data.count) bytes")
}

struct Ink {
    let name: String
    let colour: NSColor
}

let inks: [Ink] = [
    Ink(name: "black", colour: .black),
    Ink(name: "white", colour: .white),
    Ink(name: "green", colour: NSColor(srgbRed: 0x22 / 255, green: 0xC5 / 255, blue: 0x5E / 255, alpha: 1)),
]

print("Passy brand assets → \(root.path)")

// Vector first: it is the file everything else is derived from. The square file is the
// menu bar's own placement (13 by 13, mark centred); the tight one has no side padding, for
// anywhere the surrounding box is the layout.
try write(Data(svg(fill: "currentColor").utf8), "svg/passy-mark.svg")
try write(Data(tightSVG(fill: "currentColor").utf8), "svg/passy-mark-tight.svg")
for ink in inks {
    try write(Data(svg(fill: ink.name == "black" ? "#000000"
        : ink.name == "white" ? "#FFFFFF" : "#22C55E").utf8), "svg/passy-mark-\(ink.name).svg")
    try write(pdf(colour: ink.colour), "pdf/passy-mark-\(ink.name).pdf")
}

// The menu bar's own sizes: 18pt is the glyph height, and macOS asks for 1x and 2x.
for ink in inks {
    for size in [18, 36, 26, 52] {
        try write(png(size: size, colour: ink.colour), "png/passy-mark-\(ink.name)-\(size).png")
    }
    // Panel row, icon and readme sizes.
    for size in [15, 30, 16, 32, 64, 128, 256, 512, 1024] {
        try write(png(size: size, colour: ink.colour), "png/passy-mark-\(ink.name)-\(size).png")
    }
}

print("done")
