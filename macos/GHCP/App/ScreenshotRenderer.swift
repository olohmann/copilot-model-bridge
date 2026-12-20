import AppKit
import SwiftUI

/// Renders the real views, filled with `SampleData`, into PNGs for the
/// website. Each view is hosted in an offscreen window (AppKit tables need
/// real views, so `ImageRenderer` isn't enough) and captured at 2x.
///
/// `cacheDisplay` can't draw Liquid Glass or the vibrant content inside it
/// (both are composited by the window server), so glass surfaces are
/// repainted with a flat approximation, and the few vibrant elements on them
/// (sidebar rows, the sidebar toggle) are redrawn from the same titles and
/// symbols the views use.
@MainActor
enum ScreenshotRenderer {
    private static let scale: CGFloat = 2
    private static let suite = "io.lohmann.copilot-model-bridge.screenshots"
    /// In-memory only: registered defaults are never written to disk.
    private static let defaults: UserDefaults = {
        let d = UserDefaults(suiteName: suite) ?? .standard
        d.register(defaults: ["settingsTab": "integrations"])
        return d
    }()

    /// Labels for vibrant content that has to be redrawn.
    private struct Chrome {
        var sidebar: [(title: String, symbol: String)] = []
        var toolbarSymbols: [String] = []
    }

    static func run(model: AppModel) -> Never {
        guard let dir = ScreenshotMode.outputDirectory else {
            FileHandle.standardError.write(Data("usage: \(ScreenshotMode.flag) <outputDir>\n".utf8))
            exit(2)
        }
        pretendActive()
        let activityChrome = Chrome(sidebar: ActivityView.Pane.allCases.map { ($0.title, $0.symbol) },
                                    toolbarSymbols: ["sidebar.left"])
        do {
            try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
            for (suffix, appearance) in [("light", NSAppearance.Name.aqua), ("dark", .darkAqua)] {
                try write(popover(model, appearance), dir.appending(path: "popover-\(suffix).png"))
                for pane in ActivityView.Pane.allCases {
                    let host = makeHost(ActivityView(initialPane: pane).environment(model))
                    host.sceneBridgingOptions = [.title, .toolbars]
                    let w = makeWindow(size: NSSize(width: 1100, height: 640), appearance: appearance) { $0.contentView = host }
                    w.title = "Copilot Model Bridge Activity"
                    try write(captureWindow(w, appearance, chrome: activityChrome),
                              dir.appending(path: "activity-\(pane.rawValue)-\(suffix).png"))
                }
                let modelsHost = makeHost(ModelsView().environment(model))
                modelsHost.sceneBridgingOptions = [.title, .toolbars]
                let mw = makeWindow(size: NSSize(width: 1100, height: 640), appearance: appearance) { $0.contentView = modelsHost }
                mw.title = "Copilot Models"
                try write(captureWindow(mw, appearance, chrome: Chrome(toolbarSymbols: ["arrow.clockwise"])),
                          dir.appending(path: "models-\(suffix).png"))
                try write(settings(model, appearance, tab: 2), dir.appending(path: "settings-integrations-\(suffix).png"))
                try write(settings(model, appearance, tab: 3), dir.appending(path: "settings-agents-\(suffix).png"))
            }
            try write(icon(), dir.appending(path: "icon.png"))
        } catch {
            FileHandle.standardError.write(Data("render-screenshots: \(error.localizedDescription)\n".utf8))
            exit(1)
        }
        exit(0)
    }

    /// The app can't take focus from whatever is frontmost, but controls,
    /// tints and window buttons should look active. This process exits
    /// right after rendering, so the override never reaches normal use.
    private static func pretendActive() {
        let active: @convention(block) (AnyObject) -> Bool = { _ in true }
        class_replaceMethod(NSApplication.self, #selector(getter: NSApplication.isActive),
                            imp_implementationWithBlock(active), "c@:")
    }

    // MARK: Compositions

    private static func popover(_ model: AppModel, _ appearance: NSAppearance.Name) -> NSBitmapImageRep {
        let radius: CGFloat = 16
        let content = MenuBarView()
            .environment(model)
            .background(Color(nsColor: .windowBackgroundColor))
            .clipShape(.rect(cornerRadius: radius))
            .overlay(RoundedRectangle(cornerRadius: radius).strokeBorder(Color.primary.opacity(0.12), lineWidth: 0.5))
        let host = makeHost(content)
        let w = makeWindow(size: host.fittingSize, style: [.borderless], appearance: appearance) { $0.contentView = host }
        let rep = render(host, appearance)
        w.orderOut(nil)
        return framed(rep, radius: radius, margin: 32, dark: appearance == .darkAqua)
    }

    /// The Settings window: a toolbar-style tab controller like SwiftUI's
    /// `Settings` scene, showing the tab at index `tab`.
    private static func settings(_ model: AppModel, _ appearance: NSAppearance.Name, tab: Int) -> NSBitmapImageRep {
        let size = NSSize(width: 560, height: 460)
        let tabs = NSTabViewController()
        tabs.tabStyle = .toolbar
        let pages: [(String, String, AnyView)] = [
            ("General", "gearshape", AnyView(Color.clear)),
            ("Security", "lock", AnyView(Color.clear)),
            ("Integrations", "puzzlepiece.extension", AnyView(IntegrationSettings().environment(model))),
            ("Agents", "terminal", AnyView(AgentSettings().environment(model))),
        ]
        for (label, symbol, view) in pages {
            let page = view.frame(width: size.width, height: size.height).defaultAppStorage(defaults)
            let item = NSTabViewItem(viewController: NSHostingController(rootView: page))
            item.label = label
            item.image = NSImage(systemSymbolName: symbol, accessibilityDescription: label)
            tabs.addTabViewItem(item)
        }
        tabs.selectedTabViewItemIndex = tab
        let w = makeWindow(size: size, style: [.titled, .closable, .miniaturizable], appearance: appearance) { w in
            w.contentViewController = tabs
            w.toolbarStyle = .preference
        }
        w.title = pages[tab].0
        return captureWindow(w, appearance, chrome: Chrome())
    }

    private static func icon() -> NSBitmapImageRep {
        let side = 512
        let rep = bitmap(NSSize(width: side, height: side), scale: 1)
        draw(into: rep) {
            let image = NSImage(named: "AppIcon") ?? NSApp.applicationIconImage!
            image.draw(in: NSRect(x: 0, y: 0, width: side, height: side), from: .zero, operation: .copy, fraction: 1)
        }
        return rep
    }

    // MARK: Windows

    private final class OffscreenWindow: NSWindow {
        override var canBecomeKey: Bool { true }
        override var canBecomeMain: Bool { true }
        override var isKeyWindow: Bool { true }
        override var isMainWindow: Bool { true }
        override func constrainFrameRect(_ frameRect: NSRect, to screen: NSScreen?) -> NSRect { frameRect }
    }

    private static func makeHost(_ view: some View) -> NSHostingView<AnyView> {
        NSHostingView(rootView: AnyView(view.defaultAppStorage(defaults)))
    }

    private static func makeWindow(size: NSSize,
                                   style: NSWindow.StyleMask = [.titled, .closable, .miniaturizable, .resizable, .fullSizeContentView],
                                   appearance: NSAppearance.Name, configure: (NSWindow) -> Void) -> NSWindow {
        let titled = style.contains(.titled)
        let w = OffscreenWindow(contentRect: NSRect(origin: .zero, size: size), styleMask: style, backing: .buffered, defer: false)
        w.isReleasedWhenClosed = false
        w.appearance = NSAppearance(named: appearance)
        w.backgroundColor = titled ? .windowBackgroundColor : .clear
        w.isOpaque = titled
        configure(w)
        w.setContentSize(size)
        // Ordered in (and key, for active control tints) but transparent and
        // far off-screen, so nothing flashes while layout runs.
        w.alphaValue = 0
        w.setFrameOrigin(NSPoint(x: -20_000, y: -20_000))
        w.makeKeyAndOrderFront(nil)
        settle(w)
        return w
    }

    private static func settle(_ w: NSWindow) {
        for _ in 0..<4 {
            w.contentView?.layoutSubtreeIfNeeded()
            w.displayIfNeeded()
            RunLoop.current.run(until: Date().addingTimeInterval(0.2))
        }
    }

    /// The whole window including its title bar, with glass repainted.
    private static func captureWindow(_ w: NSWindow, _ appearance: NSAppearance.Name, chrome: Chrome) -> NSBitmapImageRep {
        let root = w.contentView!.superview!
        // Scroll-edge effects can't blur here and would just veil content.
        for v in descendants(of: root) where "\(type(of: v))" == "NSScrollPocket" { v.isHidden = true }
        let titlebar = descendants(of: root).first { "\(type(of: $0))" == "NSTitlebarContainerView" }
        titlebar?.isHidden = true
        settle(w)
        let rep = render(root, appearance)
        titlebar?.isHidden = false
        settle(w)
        draw(into: rep) {
            repaintGlass(in: root, root: root, appearance, chrome: chrome, excluding: titlebar)
            if let titlebar {
                drawView(titlebar, in: root, appearance)
                repaintGlass(in: titlebar, root: root, appearance, chrome: chrome)
            }
        }
        w.orderOut(nil)
        return framed(rep, radius: 16, margin: 40, dark: appearance == .darkAqua)
    }

    private static func repaintGlass(in container: NSView, root: NSView, _ appearance: NSAppearance.Name,
                                     chrome: Chrome, excluding: NSView? = nil) {
        let dark = appearance == .darkAqua
        let glasses = descendants(of: container).compactMap { $0 as? NSGlassEffectView }.filter { g in
            !g.isHiddenOrHasHiddenAncestor && g.bounds.width > 1 && g.bounds.height > 1
                && !(excluding.map { g.isDescendant(of: $0) } ?? false)
        }
        .sorted { rootRect($0, in: root).minX < rootRect($1, in: root).minX }
        // Adjacent toolbar platters form one capsule, as in a glass container.
        var groups: [(rect: NSRect, members: [NSGlassEffectView])] = []
        for g in glasses {
            let r = rootRect(g, in: root)
            if r.height <= 200, let i = groups.firstIndex(where: { $0.rect.height <= 200 && $0.rect.insetBy(dx: -2, dy: -2).intersects(r) }) {
                groups[i].rect = groups[i].rect.union(r)
                groups[i].members.append(g)
            } else {
                groups.append((r, [g]))
            }
        }
        var toolbarSymbols = chrome.toolbarSymbols[...]
        for group in groups {
            let isSidebar = group.rect.height > 200
            let rect = isSidebar ? group.rect.insetBy(dx: 8, dy: 8) : group.rect
            let radius = isSidebar ? 18 : min(rect.width, rect.height) / 2
            let path = NSBezierPath(roundedRect: rect, xRadius: radius, yRadius: radius)
            NSGraphicsContext.saveGraphicsState()
            let shadow = NSShadow()
            shadow.shadowColor = .black.withAlphaComponent(dark ? 0.35 : 0.08)
            shadow.shadowBlurRadius = isSidebar ? 10 : 4
            shadow.shadowOffset = NSSize(width: 0, height: -1)
            shadow.set()
            (dark ? NSColor(white: isSidebar ? 0.19 : 0.24, alpha: 1) : NSColor(white: isSidebar ? 0.955 : 1, alpha: 1)).setFill()
            path.fill()
            NSGraphicsContext.restoreGraphicsState()
            (dark ? NSColor.white.withAlphaComponent(0.1) : NSColor.black.withAlphaComponent(0.07)).setStroke()
            path.lineWidth = 0.5
            path.stroke()

            for g in group.members {
                if isSidebar {
                    drawSidebarRows(in: g, root: root, items: chrome.sidebar, dark: dark)
                } else if descendants(of: g).contains(where: { "\(type(of: $0))".hasPrefix("ToolbarItemHostingView") }) {
                    if let symbol = toolbarSymbols.popFirst() {
                        drawSymbol(symbol, size: 15, color: .labelColor, centeredIn: rootRect(g, in: root), appearance)
                    }
                } else if let content = g.contentView {
                    drawView(content, in: root, appearance)
                }
            }
        }
    }

    /// Redraws a SwiftUI sidebar list's rows (icon, title, selection) at the
    /// positions of the real rows.
    private static func drawSidebarRows(in glass: NSView, root: NSView, items: [(title: String, symbol: String)], dark: Bool) {
        let rows = descendants(of: glass).filter { "\(type(of: $0))" == "ListTableRowView" }
            .sorted { rootRect($0, in: root).maxY > rootRect($1, in: root).maxY }
        let appearance: NSAppearance.Name = dark ? .darkAqua : .aqua
        for (row, item) in zip(rows, items) {
            if let selection = row.subviews.first(where: { $0 is NSVisualEffectView }) {
                let r = rootRect(selection, in: root)
                (dark ? NSColor.white.withAlphaComponent(0.1) : NSColor.black.withAlphaComponent(0.07)).setFill()
                NSBezierPath(roundedRect: r, xRadius: 8, yRadius: 8).fill()
            }
            guard let cell = row.subviews.first(where: { "\(type(of: $0))" == "ListTableCellView" }) else { continue }
            let r = rootRect(cell, in: root)
            drawSymbol(item.symbol, size: 14, color: .controlAccentColor,
                       centeredIn: NSRect(x: r.minX, y: r.minY, width: 20, height: r.height), appearance)
            let font = NSFont.systemFont(ofSize: 13)
            let text = NSAttributedString(string: item.title, attributes: [.font: font, .foregroundColor: NSColor.labelColor])
            let size = text.size()
            NSAppearance(named: appearance)?.performAsCurrentDrawingAppearance {
                text.draw(at: NSPoint(x: r.minX + 28, y: r.midY - size.height / 2))
            }
        }
    }

    private static func drawSymbol(_ name: String, size: CGFloat, color: NSColor, centeredIn rect: NSRect,
                                   _ appearance: NSAppearance.Name) {
        let config = NSImage.SymbolConfiguration(pointSize: size, weight: .regular)
            .applying(.init(paletteColors: [color]))
        guard let image = NSImage(systemSymbolName: name, accessibilityDescription: nil)?.withSymbolConfiguration(config) else { return }
        let s = image.size
        NSAppearance(named: appearance)?.performAsCurrentDrawingAppearance {
            image.draw(in: NSRect(x: rect.midX - s.width / 2, y: rect.midY - s.height / 2, width: s.width, height: s.height))
        }
    }

    // MARK: Drawing

    private static func descendants(of view: NSView) -> [NSView] {
        view.subviews.flatMap { [$0] + descendants(of: $0) }
    }

    /// `view`'s frame in `root`'s bottom-left-origin coordinates.
    private static func rootRect(_ view: NSView, in root: NSView) -> NSRect {
        var r = view.convert(view.bounds, to: root)
        if root.isFlipped { r.origin.y = root.bounds.height - r.maxY }
        return r
    }

    private static func drawView(_ view: NSView, in root: NSView, _ appearance: NSAppearance.Name) {
        render(view, appearance).draw(in: rootRect(view, in: root), from: .zero, operation: .sourceOver,
                                      fraction: 1, respectFlipped: true, hints: nil)
    }

    private static func render(_ view: NSView, _ appearance: NSAppearance.Name) -> NSBitmapImageRep {
        let bounds = view.bounds
        let rep = bitmap(bounds.size, scale: scale)
        (NSAppearance(named: appearance) ?? .currentDrawing()).performAsCurrentDrawingAppearance {
            view.cacheDisplay(in: bounds, to: rep)
        }
        return rep
    }

    private static func bitmap(_ size: NSSize, scale: CGFloat) -> NSBitmapImageRep {
        let rep = NSBitmapImageRep(bitmapDataPlanes: nil, pixelsWide: Int((size.width * scale).rounded()),
                                   pixelsHigh: Int((size.height * scale).rounded()), bitsPerSample: 8,
                                   samplesPerPixel: 4, hasAlpha: true, isPlanar: false, colorSpaceName: .deviceRGB,
                                   bytesPerRow: 0, bitsPerPixel: 0)!
        rep.size = size
        return rep
    }

    private static func draw(into rep: NSBitmapImageRep, _ body: () -> Void) {
        NSGraphicsContext.saveGraphicsState()
        NSGraphicsContext.current = NSGraphicsContext(bitmapImageRep: rep)
        body()
        NSGraphicsContext.restoreGraphicsState()
    }

    /// Rounds the corners and adds a soft drop shadow on a transparent margin.
    private static func framed(_ content: NSBitmapImageRep, radius: CGFloat, margin: CGFloat, dark: Bool) -> NSBitmapImageRep {
        let size = content.size
        let out = bitmap(NSSize(width: size.width + 2 * margin, height: size.height + 2 * margin), scale: scale)
        draw(into: out) {
            let rect = NSRect(x: margin, y: margin, width: size.width, height: size.height)
            let path = NSBezierPath(roundedRect: rect, xRadius: radius, yRadius: radius)
            NSGraphicsContext.saveGraphicsState()
            let shadow = NSShadow()
            shadow.shadowColor = NSColor.black.withAlphaComponent(dark ? 0.45 : 0.18)
            shadow.shadowBlurRadius = 24
            shadow.shadowOffset = NSSize(width: 0, height: -8)
            shadow.set()
            NSColor(white: dark ? 0.15 : 1, alpha: 1).setFill()
            path.fill()
            NSGraphicsContext.restoreGraphicsState()
            path.addClip()
            content.draw(in: rect, from: .zero, operation: .copy, fraction: 1, respectFlipped: true, hints: nil)
        }
        return out
    }

    private static func write(_ rep: NSBitmapImageRep, _ url: URL) throws {
        guard let data = rep.representation(using: .png, properties: [:]) else {
            throw CocoaError(.fileWriteUnknown, userInfo: [NSFilePathErrorKey: url.path])
        }
        try data.write(to: url)
        print("wrote \(url.lastPathComponent) (\(rep.pixelsWide)×\(rep.pixelsHigh))")
    }
}
