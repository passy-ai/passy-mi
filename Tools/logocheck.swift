import AppKit

// The source artwork, not a built bundle: a checkout has the SVGs without building anything
// first, and the path is relative so the tool works for anybody. Pass a directory to look
// somewhere else: swift Tools/logocheck.swift path/to/Logos
let dir = CommandLine.arguments.count > 1 ? CommandLine.arguments[1] : "Resources/Logos"
let names = (try! FileManager.default.contentsOfDirectory(atPath: dir))
    .filter { $0.hasSuffix(".svg") }.sorted()

for n in names {
    guard let im = NSImage(contentsOfFile: dir + "/" + n) else {
        print("\(n)  LOAD-FAIL"); continue
    }
    let px = 64
    let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: px, pixelsHigh: px,
        bitsPerSample: 8, samplesPerPixel: 4, hasAlpha: true, isPlanar: false,
        colorSpaceName: .deviceRGB, bytesPerRow: 0, bitsPerPixel: 0)!
    NSGraphicsContext.saveGraphicsState()
    NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
    im.size = NSSize(width: px, height: px)
    im.draw(in: NSRect(x: 0, y: 0, width: px, height: px))
    NSGraphicsContext.restoreGraphicsState()

    var ink = 0, minX = px, maxX = 0, minY = px, maxY = 0
    for y in 0..<px { for x in 0..<px {
        if let c = rep.colorAt(x: x, y: y), c.alphaComponent > 0.05 {
            ink += 1
            minX = min(minX, x); maxX = max(maxX, x)
            minY = min(minY, y); maxY = max(maxY, y)
        }
    }}
    let cover = Double(ink) / Double(px * px) * 100
    let w = maxX - minX + 1, h = maxY - minY + 1
    let flag = (cover < 8 || cover > 92 || w < 24 || h < 24) ? "  <-- CHECK" : ""
    print(String(format: "%-14s cover=%5.1f%%  bbox=%dx%d", (n as NSString).utf8String!, cover, w, h) + flag)
}
