import GHCPCore
import SwiftUI

@main
struct GHCPApp: App {
    @NSApplicationDelegateAdaptor(AppDelegate.self) private var delegate
    private let model = AppModel.shared

    var body: some Scene {
        MenuBarExtra {
            MenuBarView()
                .environment(model)
        } label: {
            MenuBarLabel(health: model.health, inFlight: model.activity.inFlight.count)
        }
        .menuBarExtraStyle(.window)

        Window("Copilot Model Bridge Activity", id: "activity") {
            ActivityView()
                .environment(model)
                .frame(minWidth: 860, minHeight: 480)
        }
        .defaultSize(width: 1040, height: 620)

        Window("Copilot Models", id: "models") {
            ModelsView()
                .environment(model)
                .frame(minWidth: 760, minHeight: 420)
        }
        .defaultSize(width: 1000, height: 620)

        Settings {
            SettingsView()
                .environment(model)
        }
    }
}

final class AppDelegate: NSObject, NSApplicationDelegate {
    func applicationDidFinishLaunching(_ notification: Notification) {
        MainActor.assumeIsolated {
            // Hidden marketing-screenshot mode: no server, updater or network.
            if ScreenshotMode.isActive { ScreenshotRenderer.run(model: AppModel.shared) }
            AppModel.shared.updater.start()
            AppModel.shared.startServer()
        }
    }

    func applicationWillTerminate(_ notification: Notification) {
        MainActor.assumeIsolated { AppModel.shared.stopServer() }
    }
}

struct MenuBarLabel: View {
    let health: AppModel.Health
    let inFlight: Int

    var body: some View {
        HStack(spacing: 3) {
            Image(systemName: health.symbol)
            if inFlight > 0 { Text("\(inFlight)").monospacedDigit() }
        }
        .accessibilityLabel("Copilot Model Bridge: \(health.title)")
    }
}

extension AppModel.Health {
    var title: String {
        switch self {
        case .stopped: "Stopped"
        case .starting: "Starting…"
        case .running: "Running"
        case .degraded: "Needs attention"
        case .failed: "Not running"
        }
    }

    var detail: String? {
        switch self {
        case let .degraded(why), let .failed(why): why
        default: nil
        }
    }

    var symbol: String {
        switch self {
        case .stopped: "pause.circle"
        case .starting: "circle.dotted"
        case .running: "bolt.horizontal.circle.fill"
        case .degraded: "exclamationmark.triangle.fill"
        case .failed: "xmark.octagon.fill"
        }
    }

    var color: Color {
        switch self {
        case .stopped: .secondary
        case .starting: .blue
        case .running: .green
        case .degraded: .orange
        case .failed: .red
        }
    }
}

extension RequestRecord {
    var outcomeSymbol: String {
        switch outcomeValue {
        case .inFlight: "circle.dotted"
        case .success: "checkmark.circle.fill"
        case .toolCalls: "wrench.and.screwdriver.fill"
        case .error: "exclamationmark.circle.fill"
        case .timeout: "clock.badge.exclamationmark.fill"
        case .cancelled: "slash.circle"
        }
    }

    var outcomeColor: Color {
        switch outcomeValue {
        case .inFlight: .blue
        case .success: .green
        case .toolCalls: .purple
        case .error, .timeout: .red
        case .cancelled: .secondary
        }
    }

    var outcomeTitle: String {
        switch outcomeValue {
        case .inFlight: "In flight"
        case .success: "Success"
        case .toolCalls: "Tool calls"
        case .error: "Error"
        case .timeout: "Timeout"
        case .cancelled: "Cancelled"
        }
    }

    var durationText: String { Format.duration(ms: durationMs) }
}

enum Format {
    static func duration(ms: Int64) -> String {
        ms < 1000 ? "\(ms) ms" : String(format: "%.1f s", Double(ms) / 1000)
    }

    static func tokens(_ n: Int64) -> String {
        n < 1000 ? "\(n)" : n < 1_000_000 ? String(format: "%.1fk", Double(n) / 1000) : String(format: "%.1fM", Double(n) / 1_000_000)
    }

    static func uptime(_ seconds: Int64) -> String {
        let d = Duration.seconds(seconds)
        return d.formatted(.units(allowed: [.days, .hours, .minutes], width: .abbreviated, maximumUnitCount: 2))
    }
}
