import AppKit
import Foundation
import GHCPCore
import Observation
import UserNotifications

/// The app's state: supervises the server, mirrors its admin API, and drives
/// the menu bar, Activity window and the optional Raycast integration.
@MainActor @Observable
final class AppModel {
    /// The one app model. SwiftUI may evaluate scene state initializers more
    /// than once, so the server is started from the app delegate, not init.
    /// In screenshot mode this is a sample model that never starts the server.
    static let shared = ScreenshotMode.isActive ? AppModel.sample() : AppModel()

    enum Health: Equatable {
        case stopped, starting, running, degraded(String), failed(String)
    }

    let settings: AppSettings
    let supervisor = ServerSupervisor()
    let updater = UpdaterService()
    let raycast: RaycastIntegration
    let agents: AgentIntegrations

    private(set) var status: ServerStatus?
    private(set) var stats: ActivityStats?
    private(set) var activity = ActivityLog()
    private(set) var catalog: [CatalogModel] = []
    /// Every catalog model with its capabilities, from the admin API.
    private(set) var models: ModelCatalogSnapshot?
    private(set) var modelTracker: ModelChangeTracker
    private(set) var refreshingModels = false
    private(set) var connected = false
    private(set) var appliedSignature: LaunchSignature?
    /// The GitHub CLI the server takes its token from; nil when not found.
    private(set) var ghPath: String?

    private var client: AdminClient?
    private var connectionTask: Task<Void, Never>?
    private var lastNotified: [String: Date] = [:]
    private var wasAuthenticated: Bool?
    /// Invalidates a pending start when the server is stopped or restarted.
    private var startGeneration = 0
    private var signInWatch: Task<Void, Never>?

    private init() {
        settings = AppSettings()
        modelTracker = ModelChangeTracker(store: UserDefaultsTrackerStore())
        raycast = RaycastIntegration(settings: settings)
        agents = AgentIntegrations(settings: settings)
        raycast.model = self
        agents.model = self
        supervisor.onCrash = { [weak self] in self?.notifyCrash() }
    }

    /// A detached model filled with fictional data, for screenshots. It never
    /// touches UserDefaults, the Keychain, Raycast's files or the network.
    private init(sample: SampleData) {
        settings = AppSettings(sample: ())
        modelTracker = sample.modelTracker
        raycast = RaycastIntegration(settings: settings, sampleStatus: .upToDate)
        agents = AgentIntegrations(settings: settings, sampleStatus: .upToDate)
        raycast.model = self
        agents.model = self
        loadSample(sample)
    }

    static func sample() -> AppModel { AppModel(sample: .make()) }

    func loadSample(_ sample: SampleData) {
        supervisor.setPreviewState(.running)
        status = sample.status
        stats = sample.stats
        activity.replace(with: sample.records)
        catalog = sample.catalog
        models = sample.models
        connected = true
        raycast.refreshStatus()
    }

    // MARK: Server control

    var isRunning: Bool { supervisor.state == .starting || supervisor.state == .running || supervisor.restartAt != nil }

    /// Finds the GitHub CLI (which may ask the login shell, off the main
    /// thread), then starts the server.
    func startServer() {
        appliedSignature = settings.launchSignature
        agents.refreshStatus()
        startGeneration += 1
        let generation = startGeneration
        Task {
            let gh = await Self.locateGitHubCLI()
            guard generation == startGeneration, let signature = appliedSignature else { return }
            ghPath = gh
            supervisor.start(signature, ghPath: gh)
            watchAdminURL()
        }
    }

    /// Runs the (blocking) lookup on a dispatch queue, not the Swift
    /// concurrency pool.
    nonisolated static func locateGitHubCLI() async -> String? {
        await withCheckedContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                continuation.resume(returning: GitHubCLI.locate())
            }
        }
    }

    func stopServer() {
        startGeneration += 1
        connectionTask?.cancel()
        supervisor.stop()
        connected = false
        status = nil
    }

    func restartServer() {
        stopServer()
        startServer()
    }

    var needsRestart: Bool { appliedSignature != nil && appliedSignature != settings.launchSignature }

    var baseURL: URL { URL(string: "http://127.0.0.1:\(appliedSignature?.port ?? settings.port)/v1")! }
    var ollamaURL: URL { URL(string: "http://127.0.0.1:\(appliedSignature?.port ?? settings.port)")! }
    var modelsPageURL: URL { ollamaURL.appending(path: "models") }

    var health: Health {
        switch supervisor.state {
        case .stopped: return .stopped
        case .starting: return connected ? .running : .starting
        case let .portInUse(port): return .failed("Port \(port) is already in use")
        case let .crashed(why): return .failed(why)
        case let .missingHelpers(name): return .failed("Missing bundled helper: \(name)")
        case .running:
            guard let h = status?.health else { return .starting }
            if !h.authenticated { return .degraded(h.authError == nil ? "Not signed in to GitHub" : "Copilot unavailable") }
            if let q = h.primaryQuota?.bucket, !q.unlimited, q.remainingPercentage < 5 {
                return .degraded("Copilot quota nearly exhausted")
            }
            return .running
        }
    }

    // MARK: Admin connection

    private func watchAdminURL() {
        connectionTask?.cancel()
        connectionTask = Task { [weak self] in
            // Wait for the server to announce its admin listener.
            while !Task.isCancelled {
                guard let self else { return }
                if let url = self.supervisor.adminURL {
                    await self.connect(url: url, token: self.supervisor.adminToken)
                }
                try? await Task.sleep(for: .milliseconds(300))
            }
        }
    }

    private func connect(url: URL, token: String) async {
        let client = AdminClient(baseURL: url, token: token)
        self.client = client
        do {
            let s = try await client.status()
            status = s
            connected = true
            supervisor.markRunning()
            activity.replace(with: try await client.requests())
            stats = try await client.stats()
            noteHealth(s.health)
        } catch {
            connected = false
            return
        }
        await refreshCatalog()

        // Any loop ending (server gone or restarted) ends the whole connection.
        await withTaskGroup(of: Void.self) { group in
            group.addTask { [weak self] in await self?.streamEvents(client) }
            group.addTask { [weak self] in await self?.poll(client) }
            group.addTask { [weak self] in await self?.pollCatalog() }
            await group.next()
            group.cancelAll()
        }
        connected = false
    }

    private func streamEvents(_ client: AdminClient) async {
        while !Task.isCancelled, supervisor.adminURL == client.baseURL {
            do {
                for try await event in client.events() {
                    activity.apply(event)
                    if event.type == "finished", event.record.outcomeValue.isFailure {
                        notify(id: "request-error", title: "Request failed",
                               body: "\(event.record.displayModel): \(event.record.errorMessage ?? event.record.outcome)",
                               every: 60)
                    }
                }
            } catch {}
            try? await Task.sleep(for: .seconds(1))
            if let recent = try? await client.requests() { activity.replace(with: recent) }
        }
    }

    private func poll(_ client: AdminClient) async {
        while !Task.isCancelled, supervisor.adminURL == client.baseURL {
            try? await Task.sleep(for: .seconds(5))
            if let s = try? await client.status() { status = s; noteHealth(s.health) }
            if let st = try? await client.stats() { stats = st }
        }
    }

    private func pollCatalog() async {
        while !Task.isCancelled {
            do { try await Task.sleep(for: .seconds(600)) } catch { return }
            await refreshCatalog()
        }
    }

    func refreshCatalog() async {
        let key = appliedSignature?.apiKey
        if let models = try? await ModelCatalog.fetch(baseURL: baseURL, apiKey: key), !models.isEmpty {
            catalog = models
            raycast.refreshStatus()
        }
        await loadModels(refresh: false)
    }

    /// Loads the full catalog from the admin API (refresh: from Copilot) and
    /// notifies about models added or removed since the app last looked.
    func loadModels(refresh: Bool) async {
        guard let client, !refreshingModels else { return }
        refreshingModels = true
        defer { refreshingModels = false }
        let snapshot: ModelCatalogSnapshot
        do {
            snapshot = try await refresh ? client.refreshModels() : client.models()
        } catch {
            // Show why instead of "Loading models…" forever; a later load replaces it.
            if models == nil || models?.models.isEmpty == true {
                models = ModelCatalogSnapshot(models: [], error: error.localizedDescription)
            }
            return
        }
        models = snapshot
        guard snapshot.error == nil, !snapshot.models.isEmpty else { return }
        if let note = modelTracker.update(snapshot.models).notification {
            notify(id: "models", title: note.title, body: note.body, every: 0)
        }
        agents.refreshStatus()
    }

    func refreshHealth() async {
        guard let client else { return }
        if let s = try? await client.refreshHealth() { status = s; noteHealth(s.health) }
    }

    // MARK: Sign-in, logs, clipboard

    /// Signs in with the GitHub CLI: Terminal runs `gh auth login`, and the
    /// app picks up the login once it completes. Without `gh`, explains how to
    /// install it.
    func signIn() {
        Task {
            guard let gh = await Self.locateGitHubCLI() else { return showGitHubCLIMissing() }
            if gh != ghPath {
                // The server was started without this gh; restart so it uses it.
                restartServer()
            }
            runInTerminal(gh: gh)
            watchForSignIn()
        }
    }

    private func runInTerminal(gh: String) {
        let script = FileManager.default.temporaryDirectory.appending(path: "Copilot Model Bridge Sign In.command")
        let escaped = gh.replacingOccurrences(of: "'", with: "'\\''")
        let body = """
        #!/bin/zsh
        clear
        echo "Signing in to GitHub for Copilot Model Bridge…"
        '\(escaped)' auth login --hostname github.com --git-protocol https --web
        echo
        echo "Done. You can close this window; Copilot Model Bridge picks up the sign-in automatically."
        """
        do {
            try body.write(to: script, atomically: true, encoding: .utf8)
            try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: script.path)
            NSWorkspace.shared.open(script)
        } catch {
            NSAlert(error: error).runModal()
        }
    }

    /// Refreshes Copilot health every few seconds until signed in, for up to
    /// ten minutes.
    private func watchForSignIn() {
        signInWatch?.cancel()
        signInWatch = Task { [weak self] in
            for _ in 0..<200 {
                do { try await Task.sleep(for: .seconds(3)) } catch { return }
                guard let self else { return }
                await self.refreshHealth()
                if self.status?.health.authenticated == true {
                    await self.refreshCatalog()
                    return
                }
            }
        }
    }

    private func showGitHubCLIMissing() {
        let alert = NSAlert()
        alert.messageText = "GitHub CLI required"
        alert.informativeText = """
        Copilot Model Bridge uses your GitHub CLI (gh) sign-in. Install it, for example with \
        Homebrew, then click Check Again:

            brew install gh
        """
        alert.addButton(withTitle: "Check Again")
        alert.addButton(withTitle: "Copy “brew install gh”")
        alert.addButton(withTitle: "Open cli.github.com")
        alert.addButton(withTitle: "Cancel")
        NSApp.activate()
        switch alert.runModal() {
        case .alertFirstButtonReturn:
            signIn()
        case .alertSecondButtonReturn:
            copy("brew install gh")
        case .alertThirdButtonReturn:
            NSWorkspace.shared.open(URL(string: "https://cli.github.com/")!)
        default:
            break
        }
    }

    func openLogs() {
        NSWorkspace.shared.open(supervisor.log.url)
    }

    func copy(_ text: String) {
        NSPasteboard.general.clearContents()
        NSPasteboard.general.setString(text, forType: .string)
    }

    // MARK: Notifications

    func requestNotificationPermission() {
        UNUserNotificationCenter.current().requestAuthorization(options: [.alert, .sound]) { _, _ in }
    }

    private func noteHealth(_ h: CopilotHealth) {
        if wasAuthenticated == true, !h.authenticated {
            notify(id: "signed-out", title: "Copilot signed out", body: "Sign in again from the Model Bridge menu.", every: 3600)
        }
        wasAuthenticated = h.authenticated
        if let q = h.primaryQuota?.bucket, !q.unlimited, q.remainingPercentage < 10 {
            notify(id: "quota", title: "Copilot quota low",
                   body: "\(Int(q.remainingPercentage))% of your premium requests remain.", every: 6 * 3600)
        }
    }

    func notifyCrash() {
        if case let .crashed(why) = supervisor.state {
            notify(id: "crash", title: "Model Bridge server stopped", body: why, every: 300)
        }
    }

    private func notify(id: String, title: String, body: String, every interval: TimeInterval) {
        guard settings.notificationsEnabled else { return }
        if let last = lastNotified[id], Date().timeIntervalSince(last) < interval { return }
        lastNotified[id] = Date()
        let content = UNMutableNotificationContent()
        content.title = title
        content.body = body
        UNUserNotificationCenter.current().add(UNNotificationRequest(identifier: "\(id)-\(UUID())", content: content, trigger: nil))
    }
}

/// The optional, opt-in Raycast integration. When disabled it never reads or
/// writes Raycast's configuration.
@MainActor @Observable
final class RaycastIntegration {
    enum Status: Equatable {
        case disabled
        case notInstalled
        case unknown
        case notConfigured
        case upToDate
        case outOfDate(ModelChanges)
        case error(String)
    }

    struct Preview: Identifiable {
        let id = UUID()
        let removal: Bool
        let original: String
        let updated: String
        let changes: ModelChanges?
        let diff: [LineDiff.Line]
    }

    private let settings: AppSettings
    weak var model: AppModel?
    let file = RaycastConfigFile()
    private(set) var status: Status = .disabled
    var lastBackup: URL?
    /// Fixed status for screenshot mode; Raycast's files are never read then.
    private let sampleStatus: Status?

    init(settings: AppSettings, sampleStatus: Status? = nil) {
        self.settings = settings
        self.sampleStatus = sampleStatus
        refreshStatus()
    }

    static var isInstalled: Bool {
        ScreenshotMode.isActive || NSWorkspace.shared.urlForApplication(withBundleIdentifier: "com.raycast.macos") != nil
    }

    var provider: RaycastConfig.Provider? {
        guard let model, !model.catalog.isEmpty else { return nil }
        let key = model.appliedSignature?.apiKey ?? settings.apiKey
        return RaycastConfig.Provider(port: model.appliedSignature?.port ?? settings.port,
                                      apiKey: key.isEmpty ? nil : key, models: model.catalog)
    }

    func refreshStatus() {
        if let sampleStatus { status = settings.raycastEnabled ? sampleStatus : .disabled; return }
        guard settings.raycastEnabled else { status = .disabled; return }
        guard Self.isInstalled else { status = .notInstalled; return }
        guard let provider else { status = .unknown; return }
        do {
            let text = try file.read()
            let changes = try RaycastConfig.changes(from: text, to: provider)
            if !changes.providerPresent { status = .notConfigured }
            else if RaycastConfig.isUpToDate(provider, in: text) { status = .upToDate }
            else { status = .outOfDate(changes) }
        } catch {
            status = .error(error.localizedDescription)
        }
    }

    func prepareSync() throws -> Preview {
        guard let provider else { throw RaycastConfig.ConfigError.unsupportedFormat("model catalog not loaded yet") }
        let original = try file.read()
        let updated = try RaycastConfig.apply(provider, to: original)
        return Preview(removal: false, original: original, updated: updated,
                       changes: try RaycastConfig.changes(from: original, to: provider),
                       diff: masked(LineDiff.compute(old: original, new: updated), original, updated))
    }

    func prepareRemoval() throws -> Preview? {
        let original = try file.read()
        let updated = try RaycastConfig.remove(from: original)
        guard updated != original else { return nil }
        return Preview(removal: true, original: original, updated: updated, changes: nil,
                       diff: masked(LineDiff.compute(old: original, new: updated), original, updated))
    }

    func apply(_ preview: Preview) throws {
        lastBackup = try file.write(preview.updated, expecting: preview.original)
        refreshStatus()
    }

    func snippet() -> String? {
        provider.map(RaycastConfig.snippet(for:))
    }

    /// Hide every API key (any provider, old or new) in previews.
    private func masked(_ lines: [LineDiff.Line], _ texts: String...) -> [LineDiff.Line] {
        let key = model?.appliedSignature?.apiKey ?? settings.apiKey
        return RaycastConfig.maskSecrets(lines, from: texts + (key.isEmpty ? [] : ["api_keys:\n  k: \(key)\n"]))
    }
}

/// The optional, opt-in Claude Code and Codex integrations: they point each
/// agent at the bridge. A disabled integration never reads or writes the
/// agent's configuration.
@MainActor @Observable
final class AgentIntegrations {
    enum Agent: String, CaseIterable, Identifiable {
        case claudeCode, codex

        var id: String { rawValue }
        var title: String { self == .claudeCode ? "Claude Code" : "Codex" }
        var displayPath: String { self == .claudeCode ? "~/.claude/settings.json" : "~/.codex/copilot.config.toml" }
    }

    enum Status: Equatable {
        case disabled, notConfigured, upToDate, outOfDate, unknown, error(String)
    }

    struct Preview: Identifiable {
        let id = UUID()
        let agent: Agent
        let removal: Bool
        let original: String
        let updated: String
        let diff: [LineDiff.Line]
    }

    private let settings: AppSettings
    weak var model: AppModel?
    private(set) var status: [Agent: Status] = [:]
    var lastBackup: [Agent: URL] = [:]
    /// Fixed status for screenshot mode; the agents' files are never read then.
    private let sampleStatus: Status?

    init(settings: AppSettings, sampleStatus: Status? = nil) {
        self.settings = settings
        self.sampleStatus = sampleStatus
        refreshStatus()
    }

    func isEnabled(_ agent: Agent) -> Bool {
        agent == .claudeCode ? settings.claudeCodeEnabled : settings.codexEnabled
    }

    func setEnabled(_ agent: Agent, _ on: Bool) {
        if agent == .claudeCode { settings.claudeCodeEnabled = on } else { settings.codexEnabled = on }
        refreshStatus()
    }

    func file(_ agent: Agent) -> RaycastConfigFile {
        RaycastConfigFile(url: agent == .claudeCode ? ClaudeCodeConfig.defaultURL : CodexConfig.defaultURL)
    }

    private var port: Int { model?.appliedSignature?.port ?? settings.port }
    private var apiKey: String { model?.appliedSignature?.apiKey ?? settings.apiKey }

    /// The Codex profile's model: the user's pick, else one from the catalog.
    var codexModel: String? {
        if !settings.codexModel.isEmpty { return settings.codexModel }
        return CodexConfig.preferredModel(from: model?.models?.models ?? [])
    }

    var codexModels: [CopilotModel] {
        (model?.models?.models ?? []).filter { $0.isAvailable && $0.endpoints.contains("/responses") }
    }

    private func updated(_ agent: Agent, from text: String) throws -> String {
        switch agent {
        case .claudeCode:
            return try ClaudeCodeConfig.apply(.init(port: port, apiKey: apiKey), to: text)
        case .codex:
            guard let m = codexModel else { throw RaycastConfig.ConfigError.unsupportedFormat("model catalog not loaded yet") }
            return try CodexConfig.apply(.init(port: port, apiKey: apiKey, model: m), to: text)
        }
    }

    func refreshStatus() {
        for agent in Agent.allCases {
            guard isEnabled(agent) else { status[agent] = .disabled; continue }
            if let sampleStatus { status[agent] = sampleStatus; continue }
            do {
                let text = try file(agent).read()
                let present = agent == .claudeCode ? ClaudeCodeConfig.isPresent(in: text) : CodexConfig.isPresent(in: text)
                if !present { status[agent] = .notConfigured; continue }
                if agent == .codex, codexModel == nil { status[agent] = .unknown; continue }
                status[agent] = try updated(agent, from: text) == text ? .upToDate : .outOfDate
            } catch {
                status[agent] = .error(error.localizedDescription)
            }
        }
    }

    func prepare(_ agent: Agent) throws -> Preview {
        let original = try file(agent).read()
        let new = try updated(agent, from: original)
        return Preview(agent: agent, removal: false, original: original, updated: new, diff: masked(original, new))
    }

    /// Claude Code: the settings without the bridge's keys. Codex: no
    /// profile file (it is deleted).
    func prepareRemoval(_ agent: Agent) throws -> Preview? {
        let original = try file(agent).read()
        let new: String
        switch agent {
        case .claudeCode: new = try ClaudeCodeConfig.remove(from: original)
        case .codex:
            guard CodexConfig.isPresent(in: original) else { return nil }
            new = ""
        }
        guard new != original else { return nil }
        return Preview(agent: agent, removal: true, original: original, updated: new, diff: masked(original, new))
    }

    func apply(_ preview: Preview) throws {
        let file = file(preview.agent)
        if preview.agent == .codex, preview.removal {
            lastBackup[preview.agent] = try file.delete(expecting: preview.original)
        } else {
            lastBackup[preview.agent] = try file.write(preview.updated, expecting: preview.original)
        }
        refreshStatus()
    }

    /// Hides the client API key in previews.
    private func masked(_ old: String, _ new: String) -> [LineDiff.Line] {
        let lines = LineDiff.compute(old: old, new: new)
        let key = apiKey
        guard key.count >= 4 else { return lines }
        return lines.map { var l = $0; l.text = l.text.replacingOccurrences(of: key, with: "••••••"); return l }
    }
}
