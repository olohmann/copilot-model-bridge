import GHCPCore
import SwiftUI

struct SettingsView: View {
    @AppStorage("settingsTab") private var tab = "general"

    var body: some View {
        TabView(selection: $tab) {
            Tab("General", systemImage: "gearshape", value: "general") { GeneralSettings() }
            Tab("Security", systemImage: "lock", value: "security") { SecuritySettings() }
            Tab("Integrations", systemImage: "puzzlepiece.extension", value: "integrations") { IntegrationSettings() }
            Tab("Agents", systemImage: "terminal", value: "agents") { AgentSettings() }
        }
        .frame(width: 560, height: 460)
    }
}

private struct GeneralSettings: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var settings = model.settings
        Form {
            Section("Proxy") {
                TextField("Port", value: $settings.port, format: .number.grouping(.never))
                Picker("Default model", selection: $settings.defaultModel) {
                    Text("Server default").tag("")
                    ForEach(model.catalog) { Text(RaycastConfig.displayName(for: $0)).tag($0.id) }
                }
                Picker("Log level", selection: $settings.logLevel) {
                    ForEach(["debug", "info", "warn", "error"], id: \.self) { Text($0.capitalized).tag($0) }
                }
                Text("The proxy listens on 127.0.0.1 only and uses your GitHub Copilot sign-in. It serves the OpenAI API under /v1 and the Ollama API on the same port.")
                    .font(.caption).foregroundStyle(.secondary)
                if model.needsRestart {
                    HStack {
                        Text("Restart the server to apply changes.").foregroundStyle(.orange)
                        Spacer()
                        Button("Restart Now") { model.restartServer() }
                    }
                }
            }
            Section("App") {
                Toggle("Launch at login", isOn: Binding(
                    get: { _ = settings.launchAtLoginRevision; return settings.launchAtLogin },
                    set: { settings.launchAtLogin = $0 }))
                if let e = settings.launchAtLoginError { Text(e).font(.caption).foregroundStyle(.red) }
                Toggle("Notify about crashes, sign-out, low quota and model changes", isOn: $settings.notificationsEnabled)
                    .onChange(of: settings.notificationsEnabled) { _, on in if on { model.requestNotificationPermission() } }
            }
            UpdatesSection(updater: model.updater)
        }
        .formStyle(.grouped)
    }
}

private struct UpdatesSection: View {
    @Bindable var updater: UpdaterService

    var body: some View {
        Section("Updates") {
            if updater.isAvailable {
                Toggle("Automatically check for updates", isOn: $updater.automaticallyChecksForUpdates)
                Toggle(isOn: $updater.includesBetaUpdates) {
                    Text("Include beta versions")
                    Text("Pre-releases for testing, before they reach everyone.")
                }
                HStack {
                    Text(lastChecked).foregroundStyle(.secondary)
                    Spacer()
                    Button("Check Now") { updater.checkForUpdates() }
                        .disabled(!updater.canCheckForUpdates)
                }
            } else {
                Text("Updates are available in release builds.")
                    .font(.caption).foregroundStyle(.secondary)
            }
        }
    }

    private var lastChecked: String {
        guard let date = updater.lastUpdateCheckDate else { return "Last checked: Never" }
        return "Last checked: \(date.formatted(date: .abbreviated, time: .shortened))"
    }
}

private struct SecuritySettings: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        @Bindable var settings = model.settings
        Form {
            Section {
                SecureField("Client API key", text: $settings.apiKey)
                HStack {
                    Button("Generate") { settings.apiKey = ServerSupervisor.randomToken() }
                    Button("Copy") { model.copy(settings.apiKey) }.disabled(settings.apiKey.isEmpty)
                    Button("Clear", role: .destructive) { settings.apiKey = "" }.disabled(settings.apiKey.isEmpty)
                }
            } header: {
                Text("Client authentication")
            } footer: {
                Text("Optional. When set, clients must send it as a Bearer token. The proxy only accepts local connections, so most setups leave this empty. Stored in your Keychain.")
            }
            Section("Privacy") {
                Text("Copilot Model Bridge keeps request metadata (model, client, timing, tool names, token counts) in memory for the Activity view. Prompts, responses and tool arguments are never recorded.")
                    .font(.callout).foregroundStyle(.secondary)
            }
        }
        .formStyle(.grouped)
    }
}

// MARK: Integrations (optional Raycast)

struct IntegrationSettings: View {
    @Environment(AppModel.self) private var model
    @State private var preview: RaycastIntegration.Preview?
    @State private var error: String?
    @State private var confirmDisable = false
    @State private var copied = false

    var body: some View {
        @Bindable var settings = model.settings
        let raycast = model.raycast
        Form {
            Section {
                if RaycastIntegration.isInstalled {
                    Toggle("Enable Raycast integration", isOn: Binding(
                        get: { settings.raycastEnabled },
                        set: { on in
                            if on { settings.raycastEnabled = true; raycast.refreshStatus() } else { confirmDisable = true }
                        }))
                } else {
                    LabeledContent("Raycast", value: "Not installed")
                }
            } header: {
                Text("Raycast")
            } footer: {
                Text("Optional. When enabled, Copilot Model Bridge can add its own “\(RaycastConfig.providerName)” provider to Raycast’s providers.yaml. Nothing is written until you review and confirm the changes; other providers are left untouched.")
            }

            if settings.raycastEnabled, RaycastIntegration.isInstalled {
                Section("Provider") {
                    LabeledContent("Status", value: statusText(raycast.status))
                    LabeledContent("Base URL", value: model.baseURL.absoluteString)
                    LabeledContent("Models", value: "\(model.catalog.count) from the live catalog")
                    HStack {
                        Button("Sync to Raycast…") { prepare { try raycast.prepareSync() } }
                            .disabled(model.catalog.isEmpty)
                        Button(copied ? "Copied" : "Copy Snippet") {
                            if let s = raycast.snippet() { model.copy(s); copied = true }
                        }
                        .disabled(model.catalog.isEmpty)
                        Spacer()
                        Button("Remove from Raycast…", role: .destructive) { prepare { try raycast.prepareRemoval() } }
                    }
                    if let b = raycast.lastBackup {
                        Text("Backup: \(b.path)").font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                    }
                    if let error { Text(error).font(.caption).foregroundStyle(.red) }
                }
                Section("Defaults") {
                    Text("Raycast’s default models for AI Chat, Quick AI and AI Commands can’t be set from the file. After syncing, choose a “\(RaycastConfig.providerName)” model in Raycast Settings → AI.")
                        .font(.callout).foregroundStyle(.secondary)
                }
            }
        }
        .formStyle(.grouped)
        .onAppear { raycast.refreshStatus() }
        .sheet(item: $preview) { p in
            RaycastPreviewSheet(preview: p) {
                do { try raycast.apply(p); error = nil } catch { self.error = error.localizedDescription }
                preview = nil
            } cancel: { preview = nil }
        }
        .confirmationDialog("Disable the Raycast integration?", isPresented: $confirmDisable) {
            Button("Remove Provider from Raycast…") {
                settings.raycastEnabled = false
                prepare { try raycast.prepareRemoval() }
                raycast.refreshStatus()
            }
            Button("Keep Raycast Configuration") {
                settings.raycastEnabled = false
                raycast.refreshStatus()
            }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("You can remove Copilot Model Bridge’s provider from providers.yaml (you’ll review the change first) or leave it in place.")
        }
    }

    private func prepare(_ make: () throws -> RaycastIntegration.Preview?) {
        do {
            preview = try make()
            error = preview == nil ? "Raycast has no GHCP provider to remove." : nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    private func statusText(_ s: RaycastIntegration.Status) -> String {
        switch s {
        case .disabled: "Off"
        case .notInstalled: "Raycast not installed"
        case .unknown: "Waiting for the model catalog…"
        case .notConfigured: "Not added to Raycast yet"
        case .upToDate: "In sync"
        case let .outOfDate(c): "Out of date — \(c.added.count) new, \(c.removed.count) removed, \(c.changed.count) changed"
        case let .error(e): e
        }
    }
}

private struct RaycastPreviewSheet: View {
    let preview: RaycastIntegration.Preview
    let apply: () -> Void
    let cancel: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(preview.removal ? "Remove GHCP from Raycast" : "Sync GHCP to Raycast").font(.title3.bold())
            Text("~/.config/raycast/ai/providers.yaml — a backup is saved next to it.")
                .font(.caption).foregroundStyle(.secondary)
            if let c = preview.changes {
                HStack(spacing: 12) {
                    if !c.providerPresent { Label("Adds provider “\(RaycastConfig.providerName)”", systemImage: "plus.circle") }
                    if !c.added.isEmpty { Label("\(c.added.count) models added", systemImage: "plus") }
                    if !c.removed.isEmpty { Label("\(c.removed.count) removed", systemImage: "minus") }
                    if !c.changed.isEmpty { Label("\(c.changed.count) changed", systemImage: "pencil") }
                    if c.isEmpty { Label("Already in sync", systemImage: "checkmark") }
                }
                .font(.callout)
            }
            DiffLines(lines: preview.diff)
            HStack {
                Spacer()
                Button("Cancel", role: .cancel, action: cancel).keyboardShortcut(.cancelAction)
                Button(preview.removal ? "Remove" : "Apply", action: apply)
                    .keyboardShortcut(.defaultAction)
                    .disabled(preview.original == preview.updated)
            }
        }
        .padding(20)
        .frame(width: 640, height: 520)
    }
}

/// A scrollable, colored line diff of a configuration change.
struct DiffLines: View {
    let lines: [LineDiff.Line]

    var body: some View {
        ScrollView([.vertical, .horizontal]) {
            VStack(alignment: .leading, spacing: 0) {
                ForEach(lines) { line in
                    Text(prefix(line.kind) + line.text)
                        .foregroundStyle(color(line.kind))
                        .frame(maxWidth: .infinity, alignment: .leading)
                        .background(background(line.kind))
                }
            }
            .font(.system(.caption, design: .monospaced))
            .textSelection(.enabled)
            .padding(8)
        }
        .background(.background.secondary, in: .rect(cornerRadius: 6))
    }

    private func prefix(_ k: LineDiff.Kind) -> String {
        switch k { case .added: "+ "; case .removed: "- "; case .context: "  "; case .gap: "" }
    }

    private func color(_ k: LineDiff.Kind) -> Color {
        switch k { case .added: .green; case .removed: .red; case .context: .primary; case .gap: .secondary }
    }

    private func background(_ k: LineDiff.Kind) -> Color {
        switch k { case .added: .green.opacity(0.08); case .removed: .red.opacity(0.08); default: .clear }
    }
}

// MARK: Agents (optional Claude Code and Codex)

struct AgentSettings: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Form {
            ForEach(AgentIntegrations.Agent.allCases) { AgentSection(agent: $0) }
        }
        .formStyle(.grouped)
        .onAppear { model.agents.refreshStatus() }
    }
}

/// Opt-in setup of Claude Code or Codex: shows the status of the agent's
/// configuration and writes it only after the user reviewed the change.
private struct AgentSection: View {
    @Environment(AppModel.self) private var model
    let agent: AgentIntegrations.Agent
    @State private var preview: AgentIntegrations.Preview?
    @State private var error: String?
    @State private var confirmDisable = false

    var body: some View {
        @Bindable var settings = model.settings
        let agents = model.agents
        Section {
            Toggle("Enable \(agent.title) integration", isOn: Binding(
                get: { agents.isEnabled(agent) },
                set: { on in if on { agents.setEnabled(agent, true) } else { confirmDisable = true } }))
            if agents.isEnabled(agent) {
                LabeledContent("Status", value: statusText(agents.status[agent] ?? .unknown))
                if agent == .codex {
                    Picker("Model", selection: $settings.codexModel) {
                        Text("Automatic (\(agents.codexModel ?? "none"))").tag("")
                        ForEach(agents.codexModels) { Text($0.name).tag($0.id) }
                    }
                    .onChange(of: settings.codexModel) { agents.refreshStatus() }
                }
                HStack {
                    Button("Configure \(agent.title)…") { prepare { try agents.prepare(agent) } }
                    Spacer()
                    Button("Remove…", role: .destructive) { prepare { try agents.prepareRemoval(agent) } }
                }
                if let b = agents.lastBackup[agent] {
                    Text("Backup: \(b.path)").font(.caption).foregroundStyle(.secondary).textSelection(.enabled)
                }
                if let error { Text(error).font(.caption).foregroundStyle(.red) }
            }
        } header: {
            Text(agent.title)
        } footer: {
            Text(footer)
        }
        .sheet(item: $preview) { p in
            AgentPreviewSheet(preview: p) {
                do { try agents.apply(p); error = nil } catch { self.error = error.localizedDescription }
                preview = nil
            } cancel: { preview = nil }
        }
        .confirmationDialog("Disable the \(agent.title) integration?", isPresented: $confirmDisable) {
            Button("Remove from \(agent.title)…") {
                prepare { try agents.prepareRemoval(agent) }
                agents.setEnabled(agent, false)
            }
            Button("Keep \(agent.title) Configuration") { agents.setEnabled(agent, false) }
            Button("Cancel", role: .cancel) {}
        } message: {
            Text("You can remove Copilot Model Bridge’s settings from \(agent.displayPath) (you’ll review the change first) or leave them in place.")
        }
    }

    private var footer: String {
        switch agent {
        case .claudeCode:
            "Optional. Points Claude Code at this Mac’s bridge by setting ANTHROPIC_BASE_URL and ANTHROPIC_AUTH_TOKEN in \(agent.displayPath); nothing else in the file changes. Claude Code then uses your Copilot Claude models."
        case .codex:
            "Optional. Writes the profile \(agent.displayPath); your config.toml is not changed. Run codex --profile copilot to use your Copilot GPT models."
        }
    }

    private func prepare(_ make: () throws -> AgentIntegrations.Preview?) {
        do {
            preview = try make()
            error = preview == nil ? "\(agent.displayPath) has no Copilot Model Bridge settings to remove." : nil
        } catch {
            self.error = error.localizedDescription
        }
    }

    private func statusText(_ s: AgentIntegrations.Status) -> String {
        switch s {
        case .disabled: "Off"
        case .notConfigured: "Not configured yet"
        case .upToDate: "Configured"
        case .outOfDate: "Out of date (port, API key or model changed)"
        case .unknown: "Waiting for the model catalog…"
        case let .error(e): e
        }
    }
}

private struct AgentPreviewSheet: View {
    let preview: AgentIntegrations.Preview
    let apply: () -> Void
    let cancel: () -> Void

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            Text(preview.removal ? "Remove Copilot Model Bridge from \(preview.agent.title)" : "Configure \(preview.agent.title)")
                .font(.title3.bold())
            Text("\(preview.agent.displayPath) — a backup is saved next to it.")
                .font(.caption).foregroundStyle(.secondary)
            DiffLines(lines: preview.diff)
            HStack {
                Spacer()
                Button("Cancel", role: .cancel, action: cancel).keyboardShortcut(.cancelAction)
                Button(preview.removal ? "Remove" : "Apply", action: apply)
                    .keyboardShortcut(.defaultAction)
                    .disabled(preview.original == preview.updated)
            }
        }
        .padding(20)
        .frame(width: 640, height: 480)
    }
}
