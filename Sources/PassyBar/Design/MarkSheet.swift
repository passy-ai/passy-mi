import SwiftUI

/// Every mark the designed pages can draw, on one sheet, so "are the logos correct?" is a
/// picture rather than a claim.
///
/// `PassyBar --snapshot marks.png --marks [--theme light|dark]`
///
/// Three sections:
///
/// 1. **Connections** — the rows of all three lists, in the order they print, so a missing
///    file shows up where a user would meet it.
/// 2. **Other pages** — the marks the Cards, Models and cards' detail rows use.
/// 3. **Everything bundled** — every file in `Resources/Logos`, including ones no page uses
///    yet, because a wrong file is only wrong once it is referenced.
///
/// The label under each mark is the id the page passes in, not the file's own title: the
/// question is whether `mark: "qwen"` draws Qwen.
struct MarkSheet: View {
    /// Wide enough for eight cells of two-line labels: the last column of a clipped sheet is
    /// the column nobody checks.
    static let width: CGFloat = 940

    var theme: Passy.Theme

    private var ink: Color { PageStyle.ink(theme) }
    private var muted: Color { PageStyle.muted(theme) }

    var body: some View {
        VStack(alignment: .leading, spacing: 22) {
            section("Connections, Subscriptions", ConnectionMarks.subscription)
            section("Connections, Per-usage", ConnectionMarks.usage)
            section("Connections, Traces", ConnectionMarks.traces)
            section("Other pages", ConnectionMarks.pages)
            section("Every bundled file", ConnectionMarks.unreferenced)
            footnote
        }
        .padding(24)
        .frame(width: MarkSheet.width, alignment: .leading)
        .background(theme == .dark ? Color(red: 0.12, green: 0.12, blue: 0.13) : Color.white)
        // The marks read the theme from the environment, and a sheet rendered outside the
        // panel has none: without this every ink mark is white on white.
        .passyTheme(theme)
    }

    private func section(_ title: String, _ items: [(String, ConnectionsMark.Kind)]) -> some View {
        VStack(alignment: .leading, spacing: 8) {
            Text(title)
                .font(.system(size: 10, weight: .semibold))
                .tracking(0.4)
                .foregroundStyle(muted)
            LazyVGrid(
                columns: Array(repeating: GridItem(.fixed(124), alignment: .leading), count: 7),
                alignment: .leading,
                spacing: 14
            ) {
                ForEach(items, id: \.0) { item in
                    VStack(alignment: .leading, spacing: 6) {
                        HStack(spacing: 4) {
                            mark(item.1, size: 22)
                            // 16 is the size the rows actually print, so the second column of
                            // every cell is the truth and the first is the loupe.
                            mark(item.1, size: 16)
                        }
                        .frame(height: 24, alignment: .leading)
                        Text(item.0)
                            .font(.system(size: 8.5))
                            .foregroundStyle(muted)
                            .lineLimit(2)
                            .fixedSize(horizontal: false, vertical: true)
                    }
                }
            }
        }
    }

    @ViewBuilder
    private func mark(_ kind: ConnectionsMark.Kind, size: CGFloat) -> some View {
        ConnectionsMark(kind: kind, size: size)
    }

    private var footnote: some View {
        Text("Each cell: 22pt for inspection, 16pt at the size the rows print. An empty cell is a mark with no artwork.")
            .font(.system(size: 9))
            .foregroundStyle(muted)
    }
}

/// The mark ids every designed page asks for, kept next to the sheet so the list cannot drift
/// from it: a page that adds a brand has to add it here, and the capture then shows it.
enum ConnectionMarks {
    static var subscription: [(String, ConnectionsMark.Kind)] {
        ConnectionsModel.subscriptions.map { ($0.name, .brand($0.mark)) }
    }

    static var usage: [(String, ConnectionsMark.Kind)] {
        ConnectionsModel.usage.map { ($0.name, .brand($0.mark)) }
    }

    static var traces: [(String, ConnectionsMark.Kind)] {
        ConnectionsModel.traceServices.map { ($0.name, .trace($0.id)) }
    }

    @MainActor
    static var pages: [(String, ConnectionsMark.Kind)] {
        var seen: [String] = []
        var out: [(String, ConnectionsMark.Kind)] = []
        for row in ModelsModel.catalogue where !seen.contains(row.mark) {
            seen.append(row.mark)
            out.append(("Models, \(row.providerLabel)", kind(row.mark)))
        }
        for choice in CardsModel.seededProviderChoices where !seen.contains(choice.id) {
            seen.append(choice.id)
            out.append(("Cards, \(choice.label)", kind(choice.id)))
        }
        // The marks the cards' detail rows draw for trace endpoints.
        out.append(("trace laminar", .trace("laminar")))
        out.append(("trace langfuse", .trace("langfuse")))
        out.append(("trace langsmith", .trace("langsmith")))
        out.append(("trace custom", .trace("custom")))
        return out
    }

    /// Every bundled file the three lists above did not name, alphabetically. Not a wish
    /// list: these are the files already shipping with the app.
    /// Every bundled file, by its own name. Not a wish list and not filtered: this is the
    /// section that proves each shipped file renders, referenced or not. Langfuse is the one
    /// bitmap, so it is named here rather than found by the SVG scan.
    @MainActor
    static var unreferenced: [(String, ConnectionsMark.Kind)] {
        [("langfuse.png", .trace("langfuse"))]
            + ModelLogo.bundledStems.sorted().map { ($0, .brand($0)) }
    }

    @MainActor
    private static func kind(_ mark: String) -> ConnectionsMark.Kind {
        .brand(ModelLogo.stem(for: mark, provider: mark) ?? mark)
    }

    @MainActor
    private static func stem(_ mark: String) -> String {
        ModelLogo.stem(for: mark, provider: mark) ?? mark
    }
}

enum Marks {
    @MainActor
    static func render(theme: Passy.Theme, to path: String) {
        let sheet = MarkSheet(theme: theme)
        let width = MarkSheet.width
        let host = NSHostingView(rootView: sheet)
        host.frame = NSRect(x: 0, y: 0, width: width, height: 10)
        host.layoutSubtreeIfNeeded()

        let fitting = host.fittingSize
        let height = max(fitting.height, 200)
        host.frame = NSRect(x: 0, y: 0, width: width, height: height)
        host.layoutSubtreeIfNeeded()

        let scale: CGFloat = 2
        guard let rep = NSBitmapImageRep(
            bitmapDataPlanes: nil,
            pixelsWide: Int(width * scale),
            pixelsHigh: Int(height * scale),
            bitsPerSample: 8,
            samplesPerPixel: 4,
            hasAlpha: true,
            isPlanar: false,
            colorSpaceName: .deviceRGB,
            bytesPerRow: 0,
            bitsPerPixel: 0
        ) else {
            FileHandle.standardError.write(Data("could not allocate bitmap\n".utf8))
            exit(3)
        }
        rep.size = host.bounds.size
        host.cacheDisplay(in: host.bounds, to: rep)

        guard let data = rep.representation(using: .png, properties: [:]) else {
            FileHandle.standardError.write(Data("could not encode PNG\n".utf8))
            exit(3)
        }
        do {
            try data.write(to: URL(fileURLWithPath: path))
            print("wrote \(path)")
        } catch {
            FileHandle.standardError.write(Data("write failed: \(error)\n".utf8))
            exit(4)
        }
    }
}
