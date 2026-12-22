import AppKit
import SwiftUI

private enum StatusMenuMetrics {
    static let notchWidth: CGFloat = 20
    static let notchDepth: CGFloat = 7
    static let cornerRadius: CGFloat = 10
}

/// A status-item menu drawn by this app rather than by `NSMenu`.
///
/// AppKit's status menu decides on a scroll pocket when it is taller than the room it
/// believes it has, and no public switch turns that off. The right-click menu is short
/// and fixed, so a small borderless panel is both simpler and exact: every row is always
/// visible, and the chevron is only ever the submenu indicator on Cards.
@MainActor
enum StatusMenuEntry {
    case item(title: String, enabled: Bool, action: () -> Void)
    case submenu(title: String, items: [StatusMenuSubItem])
    case separator
}

@MainActor
struct StatusMenuSubItem {
    let title: String
    let enabled: Bool
    let action: () -> Void
}

@MainActor
final class StatusMenuController: NSObject {
    private let entries: [StatusMenuEntry]
    private let appearance: NSAppearance

    private var panel: StatusMenuPanel?
    private var submenuPanel: StatusMenuPanel?
    private var submenuIndex: Int?
    private var rows: [Int: MenuRowView] = [:]
    private var submenuRows: [Int: MenuRowView] = [:]
    private var eventMonitor: Any?
    private var outsideObserver: NSObjectProtocol?
    private var hideWorkItem: DispatchWorkItem?
    private var onClose: (() -> Void)?
    private var closing = false

    private let rowHeight: CGFloat = 22
    private let separatorHeight: CGFloat = 8
    private let verticalPadding: CGFloat = 4

    init(entries: [StatusMenuEntry], appearance: NSAppearance) {
        self.entries = entries
        self.appearance = appearance
        super.init()
    }

    func show(relativeTo button: NSStatusBarButton, onClose: @escaping () -> Void) {
        self.onClose = onClose

        let width = menuWidth(for: entries)
        let height = menuHeight(for: entries) + StatusMenuMetrics.notchDepth
        let panel = StatusMenuPanel(
            contentRect: NSRect(x: 0, y: 0, width: width, height: height),
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        configure(panel)
        panel.appearance = appearance
        panel.setContentSize(NSSize(width: width, height: height))

        self.panel = panel

        var notchX = width / 2
        if let anchorWindow = button.window {
            let anchor = anchorWindow.convertToScreen(button.convert(button.bounds, to: nil))
            let screen = anchorWindow.screen ?? NSScreen.main
            let visible = screen?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
            let x = min(max(anchor.midX - width / 2, visible.minX + 8), visible.maxX - width - 8)
            let top = anchor.minY - 4
            let y = max(top - height, visible.minY + 8)
            panel.setFrameOrigin(NSPoint(x: x, y: y))
            notchX = anchor.midX - x
        }
        let content = makeContent(for: entries, width: width, isSubmenu: false, notchX: notchX)
        panel.contentView = content

        eventMonitor = NSEvent.addLocalMonitorForEvents(
            matching: [.leftMouseDown, .rightMouseDown, .otherMouseDown, .keyDown]
        ) { [weak self] event in
            guard let self, self.panel?.isVisible == true else { return event }
            if event.type == .keyDown {
                if event.keyCode == 53 {
                    self.close()
                    return nil
                }
                return event
            }
            if !self.contains(NSEvent.mouseLocation) {
                self.close()
                return event
            }
            return event
        }
        outsideObserver = NotificationCenter.default.addObserver(
            forName: NSApplication.didResignActiveNotification,
            object: nil,
            queue: .main
        ) { [weak self] _ in
            Task { @MainActor in self?.close() }
        }

        NSApp.activate(ignoringOtherApps: true)
        panel.makeKeyAndOrderFront(nil)
    }

    func close() {
        guard !closing else { return }
        closing = true
        hideWorkItem?.cancel()
        hideWorkItem = nil
        if let eventMonitor {
            NSEvent.removeMonitor(eventMonitor)
            self.eventMonitor = nil
        }
        if let outsideObserver {
            NotificationCenter.default.removeObserver(outsideObserver)
            self.outsideObserver = nil
        }
        hideSubmenu()
        panel?.orderOut(nil)
        panel = nil
        let done = onClose
        onClose = nil
        DispatchQueue.main.async {
            done?()
        }
    }

    private func configure(_ panel: StatusMenuPanel) {
        panel.isOpaque = false
        panel.backgroundColor = .clear
        panel.hasShadow = true
        panel.isMovable = false
        panel.level = .popUpMenu
        panel.collectionBehavior = [.transient, .ignoresCycle, .canJoinAllSpaces]
        panel.hidesOnDeactivate = true
        panel.isReleasedWhenClosed = false
        panel.animationBehavior = .none
        panel.isFloatingPanel = true
        panel.becomesKeyOnlyIfNeeded = false
    }

    private func contains(_ point: NSPoint) -> Bool {
        if let panel, panel.isVisible, panel.frame.contains(point) { return true }
        if let submenuPanel, submenuPanel.isVisible, submenuPanel.frame.contains(point) { return true }
        return false
    }

    private func menuWidth(for entries: [StatusMenuEntry]) -> CGFloat {
        let font = NSFont.systemFont(ofSize: 13)
        let widest = entries.compactMap { entry -> CGFloat? in
            switch entry {
            case .item(let title, _, _):
                return (title as NSString).size(withAttributes: [.font: font]).width
            case .submenu(let title, _):
                return (title as NSString).size(withAttributes: [.font: font]).width
            case .separator:
                return nil
            }
        }.max() ?? 0
        return max(180, ceil(widest) + 52)
    }

    private func menuHeight(for entries: [StatusMenuEntry]) -> CGFloat {
        let rows = entries.reduce(CGFloat.zero) { total, entry in
            if case .separator = entry { return total + separatorHeight }
            return total + rowHeight
        }
        return rows + verticalPadding * 2
    }

    private func makeContent(
        for entries: [StatusMenuEntry],
        width: CGFloat,
        isSubmenu: Bool,
        notchX: CGFloat?
    ) -> MenuContentView {
        let height = menuHeight(for: entries) + (notchX == nil ? 0 : StatusMenuMetrics.notchDepth)
        let content = MenuContentView(
            frame: NSRect(x: 0, y: 0, width: width, height: height),
            notchX: notchX
        )
        let stack = NSStackView()
        stack.orientation = .vertical
        stack.alignment = .leading
        stack.spacing = 0
        stack.edgeInsets = NSEdgeInsets(
            top: verticalPadding,
            left: 4,
            bottom: verticalPadding,
            right: 4
        )
        stack.translatesAutoresizingMaskIntoConstraints = false
        content.addSubview(stack)
        NSLayoutConstraint.activate([
            stack.leadingAnchor.constraint(equalTo: content.leadingAnchor),
            stack.trailingAnchor.constraint(equalTo: content.trailingAnchor),
            stack.topAnchor.constraint(
                equalTo: content.topAnchor,
                constant: notchX == nil ? 0 : StatusMenuMetrics.notchDepth
            ),
            stack.bottomAnchor.constraint(equalTo: content.bottomAnchor),
        ])

        for (index, entry) in entries.enumerated() {
            let view: NSView
            switch entry {
            case .separator:
                view = MenuSeparatorView(frame: .zero)
            case .item(let title, let enabled, _):
                let row = MenuRowView(title: title, enabled: enabled, showsSubmenu: false)
                row.onClick = { [weak self] in self?.activate(index) }
                view = row
            case .submenu(let title, _):
                let row = MenuRowView(title: title, enabled: true, showsSubmenu: true)
                row.onClick = { [weak self] in self?.showSubmenu(for: index) }
                row.onHover = { [weak self] hovering in self?.mainRowHover(index, hovering) }
                if !isSubmenu { rows[index] = row }
                view = row
            }
            view.translatesAutoresizingMaskIntoConstraints = false
            content.rowViews[index] = view
            stack.addArrangedSubview(view)
            let rowWidth = width - 8
            let height: CGFloat
            if case .separator = entry {
                height = separatorHeight
            } else {
                height = rowHeight
            }
            NSLayoutConstraint.activate([
                view.widthAnchor.constraint(equalToConstant: rowWidth),
                view.heightAnchor.constraint(equalToConstant: height),
            ])
        }
        return content
    }

    private func activate(_ index: Int) {
        guard index >= 0, index < entries.count else { return }
        guard case .item(_, let enabled, let action) = entries[index], enabled else { return }
        close()
        action()
    }

    private func mainRowHover(_ index: Int, _ hovering: Bool) {
        guard case .submenu = entries[index] else {
            if hovering { scheduleHideSubmenu(after: 0) }
            return
        }
        if hovering {
            cancelHideSubmenu()
            showSubmenu(for: index)
        } else {
            scheduleHideSubmenu(after: 0.22)
        }
    }

    private func showSubmenu(for index: Int) {
        guard case .submenu(_, let items) = entries[index], let panel else { return }
        if submenuIndex == index, submenuPanel?.isVisible == true { return }
        cancelHideSubmenu()
        hideSubmenu()
        submenuIndex = index
        rows[index]?.setActive(true)

        let shown = items.isEmpty
            ? [StatusMenuSubItem(title: "No cards", enabled: false, action: {})]
            : items
        let width = submenuWidth(for: shown)
        let height = menuHeight(for: shown.map { .item(title: $0.title, enabled: $0.enabled, action: {}) })
        let submenu = StatusMenuPanel(
            contentRect: NSRect(x: 0, y: 0, width: width, height: height),
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        configure(submenu)
        submenu.appearance = appearance
        submenu.setContentSize(NSSize(width: width, height: height))

        let content = makeSubmenuContent(items: shown, width: width)
        content.onHoverChanged = { [weak self] hovering in
            if hovering {
                self?.cancelHideSubmenu()
            } else {
                self?.scheduleHideSubmenu(after: 0.22)
            }
        }
        submenu.contentView = content
        submenuPanel = submenu

        let row = rows[index]
        let rowScreen = row.map { panel.convertToScreen($0.convert($0.bounds, to: nil)) }
            ?? NSRect(x: panel.frame.minX, y: panel.frame.maxY, width: 0, height: 0)
        let screen = panel.screen ?? NSScreen.main
        let visible = screen?.visibleFrame ?? NSRect(x: 0, y: 0, width: 1440, height: 900)
        var x = panel.frame.maxX + 3
        if x + width > visible.maxX { x = panel.frame.minX - width - 3 }
        x = max(visible.minX + 8, x)
        var y = rowScreen.maxY - height
        y = min(max(y, visible.minY + 8), visible.maxY - height - 8)
        submenu.setFrameOrigin(NSPoint(x: x, y: y))
        panel.addChildWindow(submenu, ordered: .above)
        submenu.orderFront(nil)
    }

    private func makeSubmenuContent(
        items: [StatusMenuSubItem],
        width: CGFloat
    ) -> MenuContentView {
        let entries = items.map { StatusMenuEntry.item(title: $0.title, enabled: $0.enabled, action: {}) }
        let content = makeContent(for: entries, width: width, isSubmenu: true, notchX: nil)
        for (index, item) in items.enumerated() {
            guard let row = content.rowViews[index] as? MenuRowView else { continue }
            row.onClick = { [weak self] in self?.activateSubmenuItem(index, item: item) }
            row.onHover = { [weak self] _ in self?.cancelHideSubmenu() }
        }
        return content
    }

    private func submenuWidth(for items: [StatusMenuSubItem]) -> CGFloat {
        let font = NSFont.systemFont(ofSize: 13)
        let widest = items.map {
            ($0.title as NSString).size(withAttributes: [.font: font]).width
        }.max() ?? 0
        return max(150, ceil(widest) + 36)
    }

    private func activateSubmenuItem(_ index: Int, item: StatusMenuSubItem) {
        guard item.enabled else { return }
        close()
        item.action()
    }

    private func scheduleHideSubmenu(after delay: TimeInterval) {
        hideWorkItem?.cancel()
        let work = DispatchWorkItem { [weak self] in self?.hideSubmenu() }
        hideWorkItem = work
        DispatchQueue.main.asyncAfter(deadline: .now() + delay, execute: work)
    }

    private func cancelHideSubmenu() {
        hideWorkItem?.cancel()
        hideWorkItem = nil
    }

    private func hideSubmenu() {
        cancelHideSubmenu()
        if let submenuIndex {
            rows[submenuIndex]?.setActive(false)
        }
        submenuIndex = nil
        if let submenuPanel {
            panel?.removeChildWindow(submenuPanel)
            submenuPanel.orderOut(nil)
        }
        submenuPanel = nil
    }
}

/// Borderless panel that can take key status for its menu rows without becoming the main window.
@MainActor
final class StatusMenuPanel: NSPanel {
    override var canBecomeKey: Bool { true }
    override var canBecomeMain: Bool { false }
}

@MainActor
final class MenuContentView: NSView {
    var onHoverChanged: ((Bool) -> Void)?
    var rowViews: [Int: NSView] = [:]
    private var tracking: NSTrackingArea?

    init(frame frameRect: NSRect, notchX: CGFloat?) {
        super.init(frame: frameRect)
        wantsLayer = true

        let background = MenuBackgroundView(frame: .zero, notchX: notchX)
        background.material = .menu
        background.blendingMode = .behindWindow
        background.state = .active
        background.isEmphasized = false
        background.translatesAutoresizingMaskIntoConstraints = false
        addSubview(background)

        let outline = MenuOutlineView(frame: .zero, notchX: notchX)
        outline.translatesAutoresizingMaskIntoConstraints = false
        addSubview(outline)

        NSLayoutConstraint.activate([
            background.leadingAnchor.constraint(equalTo: leadingAnchor),
            background.trailingAnchor.constraint(equalTo: trailingAnchor),
            background.topAnchor.constraint(equalTo: topAnchor),
            background.bottomAnchor.constraint(equalTo: bottomAnchor),
            outline.leadingAnchor.constraint(equalTo: leadingAnchor),
            outline.trailingAnchor.constraint(equalTo: trailingAnchor),
            outline.topAnchor.constraint(equalTo: topAnchor),
            outline.bottomAnchor.constraint(equalTo: bottomAnchor),
        ])
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let tracking { removeTrackingArea(tracking) }
        let area = NSTrackingArea(
            rect: .zero,
            options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        tracking = area
    }

    override func mouseEntered(with event: NSEvent) {
        onHoverChanged?(true)
    }

    override func mouseExited(with event: NSEvent) {
        onHoverChanged?(false)
    }
}

private enum StatusMenuShape {
    static func path(in rect: CGRect, notchX: CGFloat?) -> CGPath {
        if let notchX {
            return ChipMenuShape(
                notch: notchX,
                notchWidth: StatusMenuMetrics.notchWidth,
                notchDepth: StatusMenuMetrics.notchDepth,
                radius: StatusMenuMetrics.cornerRadius
            ).path(in: rect).cgPath
        }
        return CGPath(
            roundedRect: rect,
            cornerWidth: StatusMenuMetrics.cornerRadius,
            cornerHeight: StatusMenuMetrics.cornerRadius,
            transform: nil
        )
    }
}

@MainActor
final class MenuBackgroundView: NSVisualEffectView {
    private let notchX: CGFloat?

    init(frame frameRect: NSRect, notchX: CGFloat?) {
        self.notchX = notchX
        super.init(frame: frameRect)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override func layout() {
        super.layout()
        guard bounds.width > 0, bounds.height > 0 else { return }
        let path = StatusMenuShape.path(in: bounds, notchX: notchX)
        maskImage = NSImage(size: bounds.size, flipped: true) { _ in
            NSColor.black.setFill()
            NSBezierPath(cgPath: path).fill()
            return true
        }
    }
}

@MainActor
final class MenuOutlineView: NSView {
    private let notchX: CGFloat?

    init(frame frameRect: NSRect, notchX: CGFloat?) {
        self.notchX = notchX
        super.init(frame: frameRect)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override var isFlipped: Bool { true }
    override func hitTest(_ point: NSPoint) -> NSView? { nil }

    override func draw(_ dirtyRect: NSRect) {
        let path = StatusMenuShape.path(in: bounds, notchX: notchX)
        let line = NSBezierPath(cgPath: path)
        line.lineWidth = 1
        NSColor.labelColor.withAlphaComponent(0.08).setStroke()
        line.stroke()
    }
}

@MainActor
final class MenuRowView: NSView {
    let title: String
    let enabled: Bool
    let showsSubmenu: Bool

    var onClick: (() -> Void)?
    var onHover: ((Bool) -> Void)?

    private var hovered = false
    private var active = false
    private var tracking: NSTrackingArea?

    init(title: String, enabled: Bool, showsSubmenu: Bool) {
        self.title = title
        self.enabled = enabled
        self.showsSubmenu = showsSubmenu
        super.init(frame: .zero)
    }

    required init?(coder: NSCoder) {
        fatalError("init(coder:) has not been implemented")
    }

    override var isFlipped: Bool { true }

    func setActive(_ on: Bool) {
        guard active != on else { return }
        active = on
        needsDisplay = true
    }

    override func updateTrackingAreas() {
        super.updateTrackingAreas()
        if let tracking { removeTrackingArea(tracking) }
        let area = NSTrackingArea(
            rect: .zero,
            options: [.mouseEnteredAndExited, .activeAlways, .inVisibleRect],
            owner: self,
            userInfo: nil
        )
        addTrackingArea(area)
        tracking = area
    }

    override func mouseEntered(with event: NSEvent) {
        guard enabled else { return }
        hovered = true
        needsDisplay = true
        onHover?(true)
    }

    override func mouseExited(with event: NSEvent) {
        guard enabled else { return }
        hovered = false
        needsDisplay = true
        onHover?(false)
    }

    override func mouseUp(with event: NSEvent) {
        guard enabled else { return }
        let point = convert(event.locationInWindow, from: nil)
        guard bounds.contains(point) else { return }
        onClick?()
    }

    override func draw(_ dirtyRect: NSRect) {
        let highlighted = enabled && (hovered || active)
        if highlighted {
            NSColor.labelColor.withAlphaComponent(0.10).setFill()
            NSBezierPath(roundedRect: bounds.insetBy(dx: 1, dy: 1), xRadius: 5, yRadius: 5).fill()
        }

        let font = NSFont.systemFont(ofSize: 13, weight: .regular)
        let color = enabled ? NSColor.labelColor : NSColor.secondaryLabelColor.withAlphaComponent(0.55)
        let attributes: [NSAttributedString.Key: Any] = [
            .font: font,
            .foregroundColor: color,
        ]
        let size = (title as NSString).size(withAttributes: attributes)
        let textRect = NSRect(
            x: 8,
            y: (bounds.height - size.height) / 2,
            width: bounds.width - (showsSubmenu ? 28 : 16),
            height: size.height
        )
        (title as NSString).draw(in: textRect, withAttributes: attributes)

        guard showsSubmenu else { return }
        let path = NSBezierPath()
        let centerX = bounds.width - 13
        let centerY = bounds.height / 2
        path.move(to: NSPoint(x: centerX - 2.5, y: centerY - 3.5))
        path.line(to: NSPoint(x: centerX + 1.5, y: centerY))
        path.line(to: NSPoint(x: centerX - 2.5, y: centerY + 3.5))
        path.lineWidth = 1.5
        path.lineCapStyle = .round
        path.lineJoinStyle = .round
        NSColor.secondaryLabelColor.withAlphaComponent(0.85).setStroke()
        path.stroke()
    }
}

@MainActor
final class MenuSeparatorView: NSView {
    override var isFlipped: Bool { true }

    override func draw(_ dirtyRect: NSRect) {
        let line = NSBezierPath()
        line.move(to: NSPoint(x: 8, y: bounds.midY))
        line.line(to: NSPoint(x: bounds.width - 8, y: bounds.midY))
        line.lineWidth = 1
        NSColor.labelColor.withAlphaComponent(0.12).setStroke()
        line.stroke()
    }
}
