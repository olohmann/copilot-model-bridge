import GHCPCore
import SwiftUI

struct MenuBarView: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openWindow) private var openWindow
    @Environment(\.openSettings) private var openSettings

    var body: some View {
        VStack(alignment: .leading, spacing: 0) {
            header
            Divider()
            recent
            if let stats = model.stats, !stats.models.isEmpty {
                Divider()
                models(stats)
            }
            if model.settings.raycastEnabled {
                Divider()
                RaycastMenuRow()
            }
            Divider()
            footer
        }
        .frame(width: 380)
    }

    // MARK: Header

    private var header: some View {
        VStack(alignment: .leading, spacing: 8) {
            HStack(alignment: .top, spacing: 10) {
                Image(systemName: model.health.symbol)
                    .font(.title2)
                    .foregroundStyle(model.health.color)
                VStack(alignment: .leading, spacing: 2) {
                    Text("Copilot Model Bridge").font(.headline)
                    Text(model.health.detail ?? model.health.title)
                        .font(.subheadline)
                        .foregroundStyle(.secondary)
                        .lineLimit(2)
                }
                Spacer()
                if model.isRunning {
                    Menu {
                        Button("Copy OpenAI Base URL (\(model.baseURL.absoluteString))") { model.copy(model.baseURL.absoluteString) }
                        Button("Copy Ollama URL (\(model.ollamaURL.absoluteString))") { model.copy(model.ollamaURL.absoluteString) }
                    } label: {
                        Label(model.baseURL.absoluteString.replacingOccurrences(of: "http://", with: ""), systemImage: "doc.on.doc")
                    } primaryAction: {
                        model.copy(model.baseURL.absoluteString)
                    }
                    .font(.caption.monospaced())
                    .menuStyle(.borderlessButton)
                    .fixedSize()
                    .help("Copy the OpenAI base URL; click and hold for the Ollama URL")
                }
            }
            if let h = model.status?.health {
                if h.authenticated {
                    account(h)
                } else if model.connected {
                    HStack {
                        Text(h.authError.map { "Copilot unavailable: \($0)" } ?? "Not signed in to GitHub.")
                            .font(.callout).foregroundStyle(.secondary)
                        Spacer()
                        Button("Sign In…") { model.signIn() }
                        Button("Refresh") { Task { await model.refreshHealth() } }
                    }
                }
            }
            if case .portInUse = model.supervisor.state {
                Text("Another process (for example a Docker container) uses this port. Change the port in Settings or stop that process.")
                    .font(.caption).foregroundStyle(.secondary)
            }
            if let next = model.supervisor.restartAt {
                Text("Restarting \(next, style: .relative)…").font(.caption).foregroundStyle(.secondary)
            }
        }
        .padding(12)
    }

    @ViewBuilder
    private func account(_ h: CopilotHealth) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            HStack {
                Label(h.login ?? "Signed in", systemImage: "person.crop.circle")
                Spacer()
                if let v = h.cliVersion { Text("CLI \(v)").foregroundStyle(.tertiary) }
            }
            .font(.caption)
            if let (name, q) = h.primaryQuota {
                if q.unlimited {
                    Text("\(name.replacingOccurrences(of: "_", with: " ").capitalized): unlimited")
                        .font(.caption).foregroundStyle(.secondary)
                } else {
                    ProgressView(value: max(0, min(100, 100 - q.remainingPercentage)), total: 100) {
                        HStack {
                            Text("Premium requests").font(.caption)
                            Spacer()
                            Text("\(q.used) / \(q.entitlement) · \(Int(q.remainingPercentage))% left")
                                .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
                        }
                    }
                    .tint(q.remainingPercentage < 10 ? .red : q.remainingPercentage < 25 ? .orange : .accentColor)
                }
            }
        }
    }

    // MARK: Activity

    private var recent: some View {
        VStack(alignment: .leading, spacing: 6) {
            HStack {
                Text("Recent requests").font(.caption).foregroundStyle(.secondary)
                Spacer()
                if let s = model.stats {
                    Text("\(s.requests) total · \(s.errors) errors").font(.caption).foregroundStyle(.tertiary)
                }
            }
            if model.activity.records.isEmpty {
                Text(model.connected ? "No requests yet. Point a client at \(model.baseURL.absoluteString)." : "Waiting for the server…")
                    .font(.callout).foregroundStyle(.secondary)
                    .padding(.vertical, 6)
            } else {
                ForEach(model.activity.records.prefix(8)) { r in
                    RequestRow(record: r)
                }
            }
        }
        .padding(12)
    }

    private func models(_ stats: ActivityStats) -> some View {
        VStack(alignment: .leading, spacing: 4) {
            Text("Models this session").font(.caption).foregroundStyle(.secondary)
            ForEach(stats.models.prefix(4)) { m in
                HStack {
                    Text(m.model).lineLimit(1)
                    Spacer()
                    Text("\(m.requests)×").monospacedDigit()
                    Text("p50 \(Format.duration(ms: m.p50Ms))").foregroundStyle(.secondary).monospacedDigit()
                    if m.errors > 0 { Text("\(m.errors) err").foregroundStyle(.red) }
                }
                .font(.caption)
            }
        }
        .padding(12)
    }

    // MARK: Footer

    private var footer: some View {
        HStack(spacing: 8) {
            if model.isRunning {
                Button("Stop", systemImage: "stop.fill") { model.stopServer() }
                Button("Restart", systemImage: "arrow.clockwise") { model.restartServer() }
                    .badge(model.needsRestart ? Text("!") : nil)
            } else {
                Button("Start", systemImage: "play.fill") { model.startServer() }
            }
            Spacer()
            Button("Models", systemImage: "square.stack.3d.up") {
                openWindow(id: "models")
                NSApp.activate()
            }
            .help("Browse Copilot models")
            Button("Activity", systemImage: "list.bullet.rectangle") {
                openWindow(id: "activity")
                NSApp.activate()
            }
            Menu {
                Button("Settings…") { openSettings(); NSApp.activate() }
                Button("Open Server Log") { model.openLogs() }
                if model.updater.isAvailable {
                    Button("Check for Updates…") {
                        NSApp.activate()
                        model.updater.checkForUpdates()
                    }
                    .disabled(!model.updater.canCheckForUpdates)
                }
                Divider()
                Button("Quit Copilot Model Bridge") {
                    model.stopServer()
                    NSApp.terminate(nil)
                }
            } label: {
                Image(systemName: "ellipsis.circle")
            }
            .menuStyle(.borderlessButton)
            .fixedSize()
        }
        .labelStyle(.iconOnly)
        .buttonStyle(.borderless)
        .padding(12)
    }
}

struct RequestRow: View {
    let record: RequestRecord

    var body: some View {
        HStack(spacing: 8) {
            if record.outcomeValue == .inFlight {
                ProgressView().controlSize(.mini)
            } else {
                Image(systemName: record.outcomeSymbol).foregroundStyle(record.outcomeColor)
            }
            VStack(alignment: .leading, spacing: 1) {
                Text(record.displayModel).lineLimit(1)
                HStack(spacing: 4) {
                    Text(record.client)
                    if !record.toolNames.isEmpty {
                        Text("· \(record.toolNames.count) tool\(record.toolNames.count == 1 ? "" : "s")")
                    }
                    if record.toolResume == true { Text("· resume") }
                    if let e = record.errorMessage, record.outcomeValue.isFailure {
                        Text("· \(e)").foregroundStyle(.red).lineLimit(1)
                    }
                }
                .font(.caption2)
                .foregroundStyle(.secondary)
            }
            Spacer()
            VStack(alignment: .trailing, spacing: 1) {
                Text(record.durationText).monospacedDigit()
                Text(record.start, style: .time).font(.caption2).foregroundStyle(.tertiary)
            }
            .font(.caption)
        }
        .help(record.errorMessage ?? record.outcomeTitle)
    }
}

struct RaycastMenuRow: View {
    @Environment(AppModel.self) private var model
    @Environment(\.openSettings) private var openSettings
    @AppStorage("settingsTab") private var settingsTab = "general"

    var body: some View {
        HStack {
            Image(systemName: "sparkle.magnifyingglass")
            Text("Raycast")
            Text(summary).foregroundStyle(.secondary).lineLimit(1)
            Spacer()
            Button(actionTitle) {
                settingsTab = "integrations"
                openSettings()
                NSApp.activate()
            }
            .buttonStyle(.borderless)
        }
        .font(.caption)
        .padding(12)
    }

    private var summary: String {
        switch model.raycast.status {
        case .disabled: "Off"
        case .notInstalled: "Not installed"
        case .unknown: "Waiting for model catalog"
        case .notConfigured: "Provider not added yet"
        case .upToDate: "In sync"
        case let .outOfDate(c): "Out of date (\(c.added.count) new, \(c.removed.count) removed, \(c.changed.count) changed)"
        case let .error(e): e
        }
    }

    private var actionTitle: String {
        switch model.raycast.status {
        case .notConfigured, .outOfDate: "Sync…"
        default: "Settings…"
        }
    }
}
