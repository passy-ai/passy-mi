import Foundation
import SwiftUI

/// SVG path data to a SwiftUI `Path`.
///
/// Why this file exists: the panel used to draw its brand marks from bundled SVG
/// files loaded through `NSImage`. `NSImage` rasterises an SVG representation when
/// it draws, and the panel set each image to 24pt before SwiftUI shrank it to the
/// 12 to 16pt a row actually uses. Every mark was therefore resampled at exactly
/// the sizes where it is read, and the rows looked like approximations of the
/// logos rather than the logos. The design reference carries the same artwork as
/// path data, which is resolution independent, so the panel parses that data and
/// hands SwiftUI a vector `Path` that is exact at any size.
///
/// The parser covers the command set the reference's artwork uses: M, L, H, V, C,
/// S, Q, T, A and Z, in absolute and relative form, including implicit repeated
/// commands, packed arc flags, and comma or whitespace separators.
///
/// Arcs need special mention. SVG describes an elliptical arc by its endpoints,
/// radii, rotation and two flags, while `Path` only accepts cubic Beziers. Each arc
/// is converted with the SVG specification's endpoint to center parameterisation
/// (section F.6.5): the endpoints are rotated into the ellipse's own frame, the
/// center and the start angle are recovered, and the sweep is split into segments
/// no larger than 90 degrees. Every segment becomes one cubic whose control points
/// sit on the segment's end tangents, scaled by 4/3 tan(delta/4), which is the
/// standard circle approximation. A 90 degree cap keeps the approximation error
/// well under a thousandth of the radius, and therefore under a pixel at every size
/// the panel draws.
enum SVGPath {

    /// Parses SVG path data in the data's own user space.
    ///
    /// No viewBox is baked in here: callers decide how the source units map onto
    /// their frame. Brand marks use a 24 unit box, the Passy mark a 13 unit box.
    static func path(from data: String) -> Path {
        var scanner = Scanner(data)
        var path = Path()
        var current = CGPoint.zero
        var subpathStart = CGPoint.zero
        var command: Character?
        // The reflected control point for S and T is only valid directly after a
        // matching curve command. Both are cleared by every other command.
        var lastCubicControl: CGPoint?
        var lastQuadControl: CGPoint?

        pathData: while true {
            scanner.skipSeparators()
            if scanner.isAtEnd { break }

            if let next = scanner.peekCommand() {
                _ = scanner.takeCommand()
                command = next
            } else if command == nil {
                break
            }

            guard let active = command else { break }

            switch active {
            case "M", "m":
                guard let x = scanner.number(), let y = scanner.number() else { break pathData }
                let target = active == "m"
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                current = target
                subpathStart = target
                path.move(to: target)
                lastCubicControl = nil
                lastQuadControl = nil
                // Further coordinate pairs after a moveto are implicit linetos.
                command = active == "M" ? "L" : "l"

            case "L", "l":
                guard let x = scanner.number(), let y = scanner.number() else { break pathData }
                let target = active == "l"
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                path.addLine(to: target)
                current = target
                lastCubicControl = nil
                lastQuadControl = nil

            case "H", "h":
                guard let x = scanner.number() else { break pathData }
                let target = CGPoint(x: active == "h" ? current.x + x : x, y: current.y)
                path.addLine(to: target)
                current = target
                lastCubicControl = nil
                lastQuadControl = nil

            case "V", "v":
                guard let y = scanner.number() else { break pathData }
                let target = CGPoint(x: current.x, y: active == "v" ? current.y + y : y)
                path.addLine(to: target)
                current = target
                lastCubicControl = nil
                lastQuadControl = nil

            case "C", "c":
                guard let x1 = scanner.number(), let y1 = scanner.number(),
                      let x2 = scanner.number(), let y2 = scanner.number(),
                      let x = scanner.number(), let y = scanner.number()
                else { break pathData }
                let relative = active == "c"
                let control1 = relative
                    ? CGPoint(x: current.x + x1, y: current.y + y1)
                    : CGPoint(x: x1, y: y1)
                let control2 = relative
                    ? CGPoint(x: current.x + x2, y: current.y + y2)
                    : CGPoint(x: x2, y: y2)
                let target = relative
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                path.addCurve(to: target, control1: control1, control2: control2)
                current = target
                lastCubicControl = control2
                lastQuadControl = nil

            case "S", "s":
                guard let x2 = scanner.number(), let y2 = scanner.number(),
                      let x = scanner.number(), let y = scanner.number()
                else { break pathData }
                let relative = active == "s"
                let control1 = reflected(lastCubicControl, around: current)
                let control2 = relative
                    ? CGPoint(x: current.x + x2, y: current.y + y2)
                    : CGPoint(x: x2, y: y2)
                let target = relative
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                path.addCurve(to: target, control1: control1, control2: control2)
                current = target
                lastCubicControl = control2
                lastQuadControl = nil

            case "Q", "q":
                guard let x1 = scanner.number(), let y1 = scanner.number(),
                      let x = scanner.number(), let y = scanner.number()
                else { break pathData }
                let relative = active == "q"
                let control = relative
                    ? CGPoint(x: current.x + x1, y: current.y + y1)
                    : CGPoint(x: x1, y: y1)
                let target = relative
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                path.addQuadCurve(to: target, control: control)
                current = target
                lastQuadControl = control
                lastCubicControl = nil

            case "T", "t":
                guard let x = scanner.number(), let y = scanner.number() else { break pathData }
                let control = reflected(lastQuadControl, around: current)
                let target = active == "t"
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                path.addQuadCurve(to: target, control: control)
                current = target
                lastQuadControl = control
                lastCubicControl = nil

            case "A", "a":
                guard let rx = scanner.number(), let ry = scanner.number(),
                      let rotation = scanner.number(),
                      let largeArc = scanner.flag(), let sweep = scanner.flag(),
                      let x = scanner.number(), let y = scanner.number()
                else { break pathData }
                let target = active == "a"
                    ? CGPoint(x: current.x + x, y: current.y + y)
                    : CGPoint(x: x, y: y)
                addArc(
                    to: &path,
                    from: current,
                    to: target,
                    radiusX: rx,
                    radiusY: ry,
                    rotationDegrees: rotation,
                    largeArc: largeArc,
                    sweep: sweep
                )
                current = target
                lastCubicControl = nil
                lastQuadControl = nil

            case "Z", "z":
                path.closeSubpath()
                current = subpathStart
                lastCubicControl = nil
                lastQuadControl = nil
                // Z takes no parameters, so a number here is malformed data.
                command = nil

            default:
                // An unknown command cannot be skipped safely; stop at the last
                // well-formed subpath rather than inventing geometry.
                break pathData
            }
        }

        return path
    }

    /// Reflection of `control` through `point`, per the S and T rules. With no
    /// preceding matching curve command, the control point is the current point.
    private static func reflected(_ control: CGPoint?, around point: CGPoint) -> CGPoint {
        guard let control else { return point }
        return CGPoint(x: 2 * point.x - control.x, y: 2 * point.y - control.y)
    }

    /// Appends an elliptical arc as a chain of cubic segments.
    ///
    /// The math follows SVG 1.1 appendix F.6.5. `rotationDegrees` rotates the
    /// ellipse's x axis; `largeArc` chooses the sweep of 180 degrees or more, and
    /// `sweep` chooses the direction. Radii that are too small to span the
    /// endpoints are scaled up exactly as the specification requires.
    private static func addArc(
        to path: inout Path,
        from start: CGPoint,
        to end: CGPoint,
        radiusX: CGFloat,
        radiusY: CGFloat,
        rotationDegrees: CGFloat,
        largeArc: Bool,
        sweep: Bool
    ) {
        // Coincident endpoints describe no arc; the command is a no-op.
        guard start != end else { return }

        var rx = abs(radiusX)
        var ry = abs(radiusY)
        // A zero radius is a straight line by definition.
        guard rx > 0, ry > 0 else {
            path.addLine(to: end)
            return
        }

        let phi = rotationDegrees * .pi / 180
        let cosPhi = cos(phi)
        let sinPhi = sin(phi)
        let dx = (start.x - end.x) / 2
        let dy = (start.y - end.y) / 2
        let x1p = cosPhi * dx + sinPhi * dy
        let y1p = -sinPhi * dx + cosPhi * dy

        let lambda = (x1p * x1p) / (rx * rx) + (y1p * y1p) / (ry * ry)
        if lambda > 1 {
            let scale = sqrt(lambda)
            rx *= scale
            ry *= scale
        }

        let numerator = rx * rx * ry * ry - rx * rx * y1p * y1p - ry * ry * x1p * x1p
        let denominator = rx * rx * y1p * y1p + ry * ry * x1p * x1p
        let sign: CGFloat = largeArc == sweep ? -1 : 1
        let coefficient = denominator > 0
            ? sign * sqrt(max(0, numerator / denominator))
            : 0
        let cxp = coefficient * (rx * y1p / ry)
        let cyp = coefficient * (-ry * x1p / rx)
        let cx = cosPhi * cxp - sinPhi * cyp + (start.x + end.x) / 2
        let cy = sinPhi * cxp + cosPhi * cyp + (start.y + end.y) / 2

        let ux = (x1p - cxp) / rx
        let uy = (y1p - cyp) / ry
        let vx = (-x1p - cxp) / rx
        let vy = (-y1p - cyp) / ry
        let startAngle = atan2(uy, ux)
        var delta = atan2(ux * vy - uy * vx, ux * vx + uy * vy)
        if !sweep, delta > 0 { delta -= 2 * .pi }
        if sweep, delta < 0 { delta += 2 * .pi }

        let segmentCount = max(1, Int(ceil(abs(delta) / (.pi / 2))))
        for segment in 0..<segmentCount {
            let t1 = startAngle + delta * CGFloat(segment) / CGFloat(segmentCount)
            let t2 = startAngle + delta * CGFloat(segment + 1) / CGFloat(segmentCount)
            let p0 = point(on: (cx, cy), rx: rx, ry: ry, cosPhi: cosPhi, sinPhi: sinPhi, angle: t1)
            let p3 = point(on: (cx, cy), rx: rx, ry: ry, cosPhi: cosPhi, sinPhi: sinPhi, angle: t2)
            let d1 = derivative(rx: rx, ry: ry, cosPhi: cosPhi, sinPhi: sinPhi, angle: t1)
            let d2 = derivative(rx: rx, ry: ry, cosPhi: cosPhi, sinPhi: sinPhi, angle: t2)
            // 4/3 tan(delta/4) is the cubic approximation of a circular arc.
            let handle = (4.0 / 3.0) * tan((t2 - t1) / 4)
            let control1 = CGPoint(x: p0.x + handle * d1.x, y: p0.y + handle * d1.y)
            let control2 = CGPoint(x: p3.x - handle * d2.x, y: p3.y - handle * d2.y)
            path.addCurve(to: p3, control1: control1, control2: control2)
        }
    }

    /// A point on the rotated ellipse at `angle`.
    private static func point(
        on center: (x: CGFloat, y: CGFloat),
        rx: CGFloat,
        ry: CGFloat,
        cosPhi: CGFloat,
        sinPhi: CGFloat,
        angle: CGFloat
    ) -> CGPoint {
        let cosAngle = cos(angle)
        let sinAngle = sin(angle)
        return CGPoint(
            x: center.x + rx * cosAngle * cosPhi - ry * sinAngle * sinPhi,
            y: center.y + rx * cosAngle * sinPhi + ry * sinAngle * cosPhi
        )
    }

    /// The ellipse's derivative at `angle`, in user space units per radian.
    private static func derivative(
        rx: CGFloat,
        ry: CGFloat,
        cosPhi: CGFloat,
        sinPhi: CGFloat,
        angle: CGFloat
    ) -> CGPoint {
        let cosAngle = cos(angle)
        let sinAngle = sin(angle)
        return CGPoint(
            x: -rx * sinAngle * cosPhi - ry * cosAngle * sinPhi,
            y: -rx * sinAngle * sinPhi + ry * cosAngle * cosPhi
        )
    }
}

// MARK: - Scanning

/// A cursor over path data. SVG's grammar is small enough that a hand-written
/// scanner is clearer than a regular expression, and it lets arc flags be read as
/// single characters even when they are packed against the next number.
private struct Scanner {
    private let characters: [Character]
    private var index = 0

    init(_ data: String) {
        characters = Array(data)
    }

    var isAtEnd: Bool {
        var probe = index
        while probe < characters.count, isSeparator(characters[probe]) { probe += 1 }
        return probe >= characters.count
    }

    mutating func skipSeparators() {
        while index < characters.count, isSeparator(characters[index]) {
            index += 1
        }
    }

    mutating func peekCommand() -> Character? {
        skipSeparators()
        guard index < characters.count, characters[index].isLetter else { return nil }
        return characters[index]
    }

    mutating func takeCommand() -> Character? {
        guard let command = peekCommand() else { return nil }
        index += 1
        return command
    }

    mutating func flag() -> Bool? {
        skipSeparators()
        guard index < characters.count else { return nil }
        switch characters[index] {
        case "0":
            index += 1
            return false
        case "1":
            index += 1
            return true
        default:
            return nil
        }
    }

    mutating func number() -> CGFloat? {
        skipSeparators()
        let start = index
        var sawDigit = false

        if index < characters.count, characters[index] == "+" || characters[index] == "-" {
            index += 1
        }
        while index < characters.count, isDigit(characters[index]) {
            index += 1
            sawDigit = true
        }
        if index < characters.count, characters[index] == "." {
            index += 1
            while index < characters.count, isDigit(characters[index]) {
                index += 1
                sawDigit = true
            }
        }
        guard sawDigit else {
            index = start
            return nil
        }

        // Only consume an exponent when it is actually followed by digits, so a
        // command letter after a number is never mistaken for part of it.
        if index < characters.count, characters[index] == "e" || characters[index] == "E" {
            var probe = index + 1
            if probe < characters.count, characters[probe] == "+" || characters[probe] == "-" {
                probe += 1
            }
            var exponentDigits = 0
            while probe < characters.count, isDigit(characters[probe]) {
                probe += 1
                exponentDigits += 1
            }
            if exponentDigits > 0 { index = probe }
        }

        let text = String(characters[start..<index])
        guard let value = Double(text) else {
            index = start
            return nil
        }
        return CGFloat(value)
    }

    private func isSeparator(_ character: Character) -> Bool {
        character == " " || character == "\n" || character == "\r"
            || character == "\t" || character == ","
    }

    private func isDigit(_ character: Character) -> Bool {
        character >= "0" && character <= "9"
    }
}
