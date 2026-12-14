import AppKit

/// Fits every logo to a square canvas that its artwork actually fills.
///
/// Two problems, one pass. Some files are drawn on a 24x24 box while their ink occupies
/// the middle 16pt — at 15pt that mark reads as a speck beside one that uses the whole
/// box. Others are not square at all, so `.scaledToFit()` letterboxes them.
///
/// The measurement is done through the same renderer the app uses (`NSImage`'s SVG
/// representation), which is also the reason this cannot simply trust its own arithmetic:
/// CoreSVG silently drops path segments it cannot parse, so a partial render reports a
/// small ink box and a rewrite based on it would crop the mark. Every file is therefore
/// re-measured after the rewrite and restored if the ink did not end up filling the box.
///
/// Usage: `swiftc -O Tools/logofit.swift -o /tmp/logofit && /tmp/logofit Resources/Logos/*.svg`
/// or point it at the built bundle. Idempotent: a second run reports "keep" for everything.

let sample = 192
/// A hair of padding so a stroke that touches the edge is not clipped by rounding.
let margin = 0.02
/// Below this the renderer is as likely to have dropped a segment as the artwork is to be
/// padded; above it there is nothing worth reclaiming. The ceiling sits below the ~96% an
/// already-fitted file measures, so a second run is a no-op: measuring includes the
/// antialiased edge, and a threshold at the measured value would creep inwards every run.
let floorCoverage = 0.70
let ceilingCoverage = 0.94

/// Fraction of the canvas the artwork's ink occupies: (x, y, width, height) in 0...1.
func inkBox(_ path: String) -> (Double, Double, Double, Double)? {
    guard let image = NSImage(contentsOfFile: path),
          let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil, pixelsWide: sample, pixelsHigh: sample,
            bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
            colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0) else { return nil }

    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    NSColor.clear.setFill()
    NSBezierPath(rect: NSRect(x: 0, y: 0, width: sample, height: sample)).fill()
    image.draw(in: NSRect(x: 0, y: 0, width: sample, height: sample))
    NSGraphicsContext.restoreGraphicsState()

    var minX = sample, minY = sample, maxX = -1, maxY = -1
    for y in 0..<sample {
        for x in 0..<sample {
            guard let pixel = rep.colorAt(x: x, y: y), pixel.alphaComponent > 0.04 else { continue }
            if x < minX { minX = x }
            if x > maxX { maxX = x }
            if y < minY { minY = y }
            if y > maxY { maxY = y }
        }
    }
    guard maxX >= 0 else { return nil }
    return (
        Double(minX) / Double(sample), Double(minY) / Double(sample),
        Double(maxX - minX + 1) / Double(sample), Double(maxY - minY + 1) / Double(sample)
    )
}

let viewBox = try! NSRegularExpression(pattern: "viewBox\\s*=\\s*\"([^\"]+)\"")
let number: (Double) -> String = { value in
    let text = String(format: "%.3f", value)
    return text.hasSuffix(".000") ? String(text.dropLast(4)) : text
}

for path in CommandLine.arguments.dropFirst() {
    guard let data = FileManager.default.contents(atPath: path),
          var text = String(data: data, encoding: .utf8) else { continue }
    let name = (path as NSString).lastPathComponent

    guard let before = inkBox(path) else {
        print("skip \(name): nothing rendered")
        continue
    }
    let coverage = max(before.2, before.3)
    guard coverage >= floorCoverage else {
        print("keep \(name): ink \(Int(coverage * 100))% — as likely a dropped segment as padding")
        continue
    }
    guard coverage <= ceilingCoverage else {
        print("keep \(name): ink \(Int(coverage * 100))%")
        continue
    }

    let match = viewBox.firstMatch(in: text, range: NSRange(text.startIndex..<text.endIndex, in: text))
    guard let match, let attribute = Range(match.range(at: 1), in: text) else {
        print("keep \(name): no viewBox")
        continue
    }
    let parts = text[attribute]
        .replacingOccurrences(of: ",", with: " ")
        .split(separator: " ")
        .compactMap { Double($0) }
    guard parts.count == 4 else {
        print("keep \(name): viewBox is not four numbers")
        continue
    }

    // The ink, in the artwork's own coordinates.
    let (vx, vy, vw, vh) = (parts[0], parts[1], parts[2], parts[3])
    let inkX = vx + before.0 * vw
    let inkY = vy + before.1 * vh
    let inkW = before.2 * vw
    let inkH = before.3 * vh

    // Square around the ink's centre, so the mark touches one axis and is centred on the
    // other. Padding, never cropping.
    let side = max(inkW, inkH) * (1 + margin)
    let originX = inkX + inkW / 2 - side / 2
    let originY = inkY + inkH / 2 - side / 2

    let original = text
    text = String(text[text.startIndex..<attribute.lowerBound])
        + "\(number(originX)) \(number(originY)) \(number(side)) \(number(side))"
        + String(text[attribute.upperBound...])
    try? text.data(using: .utf8)?.write(to: URL(fileURLWithPath: path))

    guard let after = inkBox(path), max(after.2, after.3) >= 0.93 else {
        try? original.data(using: .utf8)?.write(to: URL(fileURLWithPath: path))
        print("revert \(name): ink did not fill the canvas, kept the original viewBox")
        continue
    }
    print("fit \(name): ink \(Int(coverage * 100))% -> \(Int(max(after.2, after.3) * 100))%")
}
