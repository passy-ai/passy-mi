import AppKit
import SwiftUI

/// A chip's menu, drawn instead of presented.
///
/// The system popover draws its arrow from the same glass bezel that gives the panel its
/// notch — but on a menu-sized window that bezel comes out about 55pt wide and 3pt deep,
/// against the panel's 28 x 10.5. Side by side the menu's dip reads as a soft wave next to a
/// pointed notch, which was the one thing about these menus that did not match the panel.
///
/// So the card and its dip are drawn here: the panel's hump at the size a menu needs, the
/// same fill, hairline and shadow the row cards use. The menu closes the way a menu should —
/// a press outside it is swallowed, so the click that dismisses does not also press whatever
/// was under it.
struct ChipMenuShape: Shape {
    /// The centre of the dip, in the shape's own coordinates.
    var notch: CGFloat
    var notchWidth: CGFloat = 20
    var notchDepth: CGFloat = 7
    var radius: CGFloat = 12

    func path(in rect: CGRect) -> Path {
        // A negative notch is a plain card. The dip says "this hangs off that chip", which is
        // only worth drawing when the menu is small enough to be a tray: on a list of provider
        // accounts the point was lost under the rows, and the dip's own height cost the first
        // row its top padding.
        guard notch >= 0 else {
            return Path(
                roundedRect: rect,
                cornerRadius: min(radius, min(rect.width, rect.height) / 2),
                style: .continuous
            )
        }
        let r = min(radius, max(0, rect.height - notchDepth) / 2, rect.width / 2)
        let body = rect.minY + notchDepth
        // The dip is held clear of the corners: a hump that runs into a rounded corner is a
        // wart, not a pointer.
        let mid = min(
            max(notch, rect.minX + r + notchWidth / 2),
            rect.maxX - r - notchWidth / 2
        )
        let left = mid - notchWidth / 2
        let right = mid + notchWidth / 2

        var path = Path()
        path.move(to: CGPoint(x: rect.minX + r, y: body))
        path.addLine(to: CGPoint(x: left, y: body))
        // Two cubics, not a triangle: the panel's notch is a curve with a rounded crown, and
        // a straight-sided arrow beside it reads as a different object.
        path.addCurve(
            to: CGPoint(x: mid, y: rect.minY),
            control1: CGPoint(x: left + notchWidth * 0.3, y: body),
            control2: CGPoint(x: mid - notchWidth * 0.3, y: rect.minY)
        )
        path.addCurve(
            to: CGPoint(x: right, y: body),
            control1: CGPoint(x: mid + notchWidth * 0.3, y: rect.minY),
            control2: CGPoint(x: right - notchWidth * 0.3, y: body)
        )

        path.addLine(to: CGPoint(x: rect.maxX - r, y: body))
        path.addArc(
            center: CGPoint(x: rect.maxX - r, y: body + r), radius: r,
            startAngle: .degrees(-90), endAngle: .degrees(0), clockwise: false
        )
        path.addLine(to: CGPoint(x: rect.maxX, y: rect.maxY - r))
        path.addArc(
            center: CGPoint(x: rect.maxX - r, y: rect.maxY - r), radius: r,
            startAngle: .degrees(0), endAngle: .degrees(90), clockwise: false
        )
        path.addLine(to: CGPoint(x: rect.minX + r, y: rect.maxY))
        path.addArc(
            center: CGPoint(x: rect.minX + r, y: rect.maxY - r), radius: r,
            startAngle: .degrees(90), endAngle: .degrees(180), clockwise: false
        )
        path.addLine(to: CGPoint(x: rect.minX, y: body + r))
        path.addArc(
            center: CGPoint(x: rect.minX + r, y: body + r), radius: r,
            startAngle: .degrees(180), endAngle: .degrees(270), clockwise: false
        )
        path.closeSubpath()
        return path
    }
}

/// The row a chip's menu hangs from: its own coordinate space, and its width.
enum ChipMenuSpace {
    static let name = "chipMenuRow"
}

private struct ChipMenuHostKey: EnvironmentKey {
    /// The panel's content width, which is also a row's width before it is measured.
    static let defaultValue: CGFloat = 412
}

extension EnvironmentValues {
    var chipMenuHost: CGFloat {
        get { self[ChipMenuHostKey.self] }
        set { self[ChipMenuHostKey.self] = newValue }
    }
}

/// The panel's own frame on screen. A menu is drawn inside the page and the page is taller
/// than the window, so a control one line above the floor has room under it in the document
/// and none in the window: the list then opens past the window's edge, where nothing can be
/// read or pressed.
private struct ChipMenuPanelKey: EnvironmentKey {
    static let defaultValue: CGRect = .zero
}

extension EnvironmentValues {
    var chipMenuPanel: CGRect {
        get { self[ChipMenuPanelKey.self] }
        set { self[ChipMenuPanelKey.self] = newValue }
    }
}

private struct ChipMenuHeightKey: PreferenceKey {
    static var defaultValue: CGFloat = 0
    static func reduce(value: inout CGFloat, nextValue: () -> CGFloat) {
        value = max(value, nextValue())
    }
}

private struct ChipRowWidthKey: PreferenceKey {
    static var defaultValue: CGFloat = 412
    static func reduce(value: inout CGFloat, nextValue: () -> CGFloat) {
        value = max(value, nextValue())
    }
}

/// The click and the key that close a menu.
///
/// A local monitor rather than a transparent catcher: the menu is drawn inside the page, so
/// there is nothing behind it to catch a press, and a catcher large enough to cover the panel
/// would also cover the chip that opened the menu.
private struct ChipMenuDismiss: NSViewRepresentable {
    var onDismiss: () -> Void

    func makeNSView(context: Context) -> NSView {
        let view = Probe()
        view.onDismiss = onDismiss
        return view
    }

    func updateNSView(_ nsView: NSView, context: Context) {
        (nsView as? Probe)?.onDismiss = onDismiss
    }

    static func dismantleNSView(_ nsView: NSView, coordinator: ()) {
        (nsView as? Probe)?.stop()
    }

    final class Probe: NSView {
        var onDismiss: (() -> Void)?
        private var mouse: Any?
        private var keys: Any?
        private var resign: NSObjectProtocol?

        override func viewDidMoveToWindow() {
            super.viewDidMoveToWindow()
            if window == nil { stop() } else { start() }
        }

        override func hitTest(_ point: NSPoint) -> NSView? { nil }

        private func start() {
            guard mouse == nil, let window else { return }
            mouse = NSEvent.addLocalMonitorForEvents(matching: [.leftMouseDown, .rightMouseDown]) {
                [weak self] event in
                guard let self else { return event }
                if self.bounds.contains(self.convert(event.locationInWindow, from: nil)),
                   event.window === window {
                    return event
                }
                self.onDismiss?()
                // Swallowed: the press belongs to closing the menu, not to what was under it.
                return nil
            }
            keys = NSEvent.addLocalMonitorForEvents(matching: [.keyDown]) { [weak self] event in
                guard event.keyCode == 53 else { return event }
                self?.onDismiss?()
                return nil
            }
            // The panel is transient: a menu left open behind a closed panel would greet the
            // next visit already down.
            resign = NotificationCenter.default.addObserver(
                forName: NSWindow.didResignKeyNotification, object: window, queue: .main
            ) { [weak self] _ in self?.onDismiss?() }
        }

        func stop() {
            if let mouse { NSEvent.removeMonitor(mouse) }
            if let keys { NSEvent.removeMonitor(keys) }
            if let resign { NotificationCenter.default.removeObserver(resign) }
            mouse = nil
            keys = nil
            resign = nil
        }

        deinit { stop() }
    }
}

/// The card: the dip, the fill, the hairline, the shadow.
struct ChipMenuCard<Content: View>: View {
    @Environment(\.passyTheme) private var theme
    var notch: CGFloat
    var width: CGFloat
    /// A card holding one line, like an empty answer: the padding a list wants above its
    /// first row and under its last would sit around that line as an empty frame.
    var snug = false
    var onDismiss: () -> Void
    @ViewBuilder var content: () -> Content

    var body: some View {
        content()
            .frame(width: width, alignment: .leading)
            .padding(.vertical, snug ? 2 : 4)
            .padding(.top, notch >= 0 ? 7 : 0)
            .background(
                ChipMenuShape(notch: notch)
                    .fill(PageStyle.solidCard(theme))
                    .shadow(color: .black.opacity(0.22), radius: 16, x: 0, y: 9)
            )
            .overlay(
                ChipMenuShape(notch: notch)
                    .stroke(PageStyle.rule(theme), lineWidth: 1)
            )
            .background(ChipMenuDismiss(onDismiss: onDismiss))
    }
}

/// The natural width of one menu's content, so the card can be as wide as what is in it
/// rather than as wide as the widest menu that could ever share the same chip.
struct ChipMenuWidthKey: PreferenceKey {
    static var defaultValue: CGFloat = 0
    static func reduce(value: inout CGFloat, nextValue: () -> CGFloat) {
        value = max(value, nextValue())
    }
}

/// "One of my chips has its menu down" — read by the row, which lifts itself above the card
/// underneath. A menu is drawn inside the page, so without the lift the card below it paints
/// later and prints through the menu.
struct ChipMenuOpenKey: PreferenceKey {
    static var defaultValue = false
    static func reduce(value: inout Bool, nextValue: () -> Bool) { value = value || nextValue() }
}

private struct ChipMenuRaise: ViewModifier {
    /// What the block is when nothing is open: the card draws over a lit ring tip, and this
    /// must not take that away just because no menu is down.
    var base: CGFloat
    @State private var open = false

    func body(content: Content) -> some View {
        content
            .onPreferenceChange(ChipMenuOpenKey.self) { open = $0 }
            .zIndex(open ? 5 : base)
    }
}

private struct ChipMenuLift: ViewModifier {
    @State private var open = false
    @State private var width: CGFloat = 412

    func body(content: Content) -> some View {
        content
            .coordinateSpace(name: ChipMenuSpace.name)
            .background(
                GeometryReader { proxy in
                    Color.clear.preference(key: ChipRowWidthKey.self, value: proxy.size.width)
                }
            )
            .onPreferenceChange(ChipRowWidthKey.self) { width = $0 }
            .onPreferenceChange(ChipMenuOpenKey.self) { open = $0 }
            .environment(\.chipMenuHost, width)
            .zIndex(open ? 5 : 0)
    }
}

/// Where a menu's card lines up with the control that opened it.
enum ChipMenuEdge {
    /// The card's left edge is the control's: what a row of chips does, so the list opens
    /// under the chip it belongs to and not half under its neighbour.
    case leading
    /// The card's right edge is the control's: for a select at the end of a row.
    case trailing
}

private struct ChipMenuModifier<Menu: View>: ViewModifier {
    @Binding var isOpen: Bool
    var width: CGFloat
    var snug = false
    var edge: ChipMenuEdge = .leading
    @ViewBuilder var menu: () -> Menu

    @Environment(\.chipMenuHost) private var host: CGFloat
    @Environment(\.chipMenuPanel) private var panel: CGRect
    @State private var chip: CGRect = .zero
    @State private var chipGlobal: CGRect = .zero
    @State private var measured: CGFloat = 0
    @State private var menuHeight: CGFloat = 0

    func body(content: Content) -> some View {
        content
            // The chip's frame inside its row, not on screen: a capture has no window, and a
            // popover's content sits at a window origin that has nothing to do with the page.
            .background(
                GeometryReader { proxy in
                    let frame = proxy.frame(in: .named(ChipMenuSpace.name))
                    let onScreen = proxy.frame(in: .global)
                    Color.clear
                        .onAppear { chip = frame; chipGlobal = onScreen }
                        .onChange(of: frame) { _, new in chip = new }
                        .onChange(of: onScreen) { _, new in chipGlobal = new }
                }
            )
            .overlay(alignment: .topLeading) {
                if isOpen, chip.width > 0 {
                    ChipMenuCard(
                        // No dip: these are lists, not pointers.
                        notch: -1,
                        width: cardWidth,
                        snug: snug,
                        onDismiss: { isOpen = false },
                        content: menu
                    )
                    // The offset is the distance from the chip's own leading edge to where the
                    // card wants to start, so a clamped menu still points its dip at the chip
                    // it belongs to.
                    .offset(x: cardX - chip.minX, y: menuY)
                    .transition(.opacity)
                }
            }
            // A copy of the menu, laid out at its natural width and never drawn: the width a
            // card should have is a fact only the content knows. An overlay, not a background
            // with a zero frame: a zero frame left the copy nothing to lay out into, so every
            // measurement came back empty and every card fell to the 104-point floor, clipping
            // the labels the width was there to fit.
            .overlay {
                if isOpen {
                    menu()
                        .fixedSize(horizontal: true, vertical: false)
                        .background(
                            GeometryReader { proxy in
                                Color.clear
                                    .preference(key: ChipMenuWidthKey.self, value: proxy.size.width)
                                    .preference(key: ChipMenuHeightKey.self, value: proxy.size.height)
                            }
                        )
                        .hidden()
                        .allowsHitTesting(false)
                }
            }
            .onPreferenceChange(ChipMenuWidthKey.self) { measured = $0 }
            .onPreferenceChange(ChipMenuHeightKey.self) { menuHeight = $0 }
            .animation(.easeOut(duration: 0.12), value: isOpen)
            .preference(key: ChipMenuOpenKey.self, value: isOpen)
    }

    /// How far below the control the list starts, and whether it starts above it instead.
    ///
    /// Room is decided on screen rather than in the page: the page scrolls and the window does
    /// not, so the honest question is how much window is left under the control.
    private var opensUpward: Bool {
        guard panel.height > 0, menuHeight > 0 else { return false }
        let below = panel.maxY - chipGlobal.maxY - 8
        let above = chipGlobal.minY - panel.minY - 8
        return below < min(menuHeight, 120) && above > below
    }

    private var menuY: CGFloat {
        opensUpward ? -(menuHeight + 6) : 34
    }

    /// As wide as the content, capped by the width its caller asked for and by the row.
    ///
    /// The fixed widths came first and they were wrong in both directions: 168 cut account
    /// labels at the ellipsis, and the same card under "Claude, Cursor, OpenCode" was mostly
    /// empty on the right. The tick slot and the row padding are what the floor is for, so a
    /// card holding one line has no floor: an empty answer that measured 90 points was drawn
    /// at 104 and left a strip of nothing after the sentence.
    private var cardWidth: CGFloat {
        let limit = max(120, host - 28)
        let cap = min(width, limit)
        guard measured > 0 else { return cap }
        return min(snug ? measured : max(measured, 104), cap)
    }

    /// The menu's left edge in the row, kept off the row's edges.
    private var cardX: CGFloat {
        // Clear of the panel's own rounded edge: a menu flush with it loses its corner, and
        // a select at the end of a row needs the full margin for its card's right corner.
        // A chip's card starts at the chip, so it only needs a hair of clearance: 14 there
        // pushed the card a dozen points right of the control that opened it.
        let limit = max(14, host - cardWidth - 14)
        switch edge {
        case .leading:
            return min(max(chip.minX, 4), limit)
        case .trailing:
            return min(max(chip.maxX - cardWidth, 14), limit)
        }
    }
}

extension View {
    /// Hangs a menu under a chip, with the panel's dip and the panel's shadow.
    func chipMenu<Menu: View>(
        isOpen: Binding<Bool>,
        width: CGFloat,
        snug: Bool = false,
        edge: ChipMenuEdge = .leading,
        @ViewBuilder menu: @escaping () -> Menu
    ) -> some View {
        modifier(ChipMenuModifier(isOpen: isOpen, width: width, snug: snug, edge: edge, menu: menu))
    }

    /// Keeps a row of chips above the card under it while one of their menus is open.
    func liftsOpenChipMenu() -> some View {
        modifier(ChipMenuLift())
    }

    /// Raises the whole block that holds the chips, not just the row inside it. A menu is
    /// drawn inside its card; the card's own siblings still paint after it, so on a page
    /// where the chips live inside a card (Utility's spend card) the rows under the card
    /// printed straight through the open menu.
    func raisesOpenChipMenu(base: CGFloat = 0) -> some View {
        modifier(ChipMenuRaise(base: base))
    }
}
