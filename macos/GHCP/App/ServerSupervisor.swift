import Foundation
import GHCPCore
import Observation

/// Launches and supervises the bundled `copilot-model-bridge`, which authenticates with
/// the user's GitHub CLI login. Restarts it with exponential backoff after
/// crashes; a busy port is reported instead of retried.
@MainActor @Observable
final class ServerSupervisor {
    enum State: Equatable {
        case stopped
        case starting
        case running
        case portInUse(Int)
        case crashed(String)
        case missingHelpers(String)
    }

    private(set) var state: State = .stopped
    /// Set once the server reports its admin listener.
    private(set) var adminURL: URL?
    private(set) var adminToken = ""
    private(set) var lastErrorLine: String?
    private(set) var restartAt: Date?
    /// Invoked after an unexpected exit.
    var onCrash: (() -> Void)?

    let log = LogWriter()
    private var process: Process?
    private var launchedAt = Date()
    private var backoff = RestartBackoff()
    private var wantRunning = false
    private var signature: LaunchSignature?
    private var ghPath: String?
    private var restartTask: Task<Void, Never>?

    /// Exit code the server uses when its listen address is already taken.
    private static let exitPortInUse: Int32 = 3

    static var helpersURL: URL {
        Bundle.main.bundleURL.appending(path: "Contents/Helpers")
    }

    /// Starts the server; `ghPath` is the GitHub CLI it should take the token from.
    func start(_ signature: LaunchSignature, ghPath: String?) {
        self.signature = signature
        self.ghPath = ghPath
        wantRunning = true
        backoff.reset()
        launch()
    }

    func stop() {
        wantRunning = false
        restartTask?.cancel()
        restartAt = nil
        terminate()
        state = .stopped
        adminURL = nil
    }


    /// Called when the admin API answered, i.e. the server is fully up.
    func markRunning() {
        if state == .starting { state = .running }
    }

    /// Screenshot mode only: show a state without launching anything.
    func setPreviewState(_ state: State) {
        self.state = state
    }

    private func launch() {
        guard let signature else { return }
        if let running = process, running.isRunning { return }
        let server = Self.helpersURL.appending(path: "copilot-model-bridge")
        guard FileManager.default.isExecutableFile(atPath: server.path) else {
            state = .missingHelpers(server.lastPathComponent)
            return
        }

        adminURL = nil
        adminToken = Self.randomToken()
        lastErrorLine = nil
        state = .starting

        let p = Process()
        p.executableURL = server
        p.environment = Self.environment(for: signature, token: adminToken, ghPath: ghPath)
        p.currentDirectoryURL = FileManager.default.temporaryDirectory
        let out = Pipe()
        p.standardOutput = out
        p.standardError = out
        out.fileHandleForReading.readabilityHandler = { [weak self, log] handle in
            let data = handle.availableData
            guard !data.isEmpty else { return }
            log.append(data)
            let lines = String(decoding: data, as: UTF8.self).split(separator: "\n").map(String.init)
            Task { @MainActor in self?.handle(lines) }
        }
        p.terminationHandler = { [weak self] proc in
            let code = proc.terminationStatus
            out.fileHandleForReading.readabilityHandler = nil
            Task { @MainActor in self?.exited(proc, code: code) }
        }
        do {
            launchedAt = Date()
            try p.run()
            process = p
            log.appendLine("Copilot Model Bridge: started copilot-model-bridge (pid \(p.processIdentifier))")
        } catch {
            state = .crashed("Failed to launch server: \(error.localizedDescription)")
        }
    }

    private func handle(_ lines: [String]) {
        for line in lines {
            guard let data = line.data(using: .utf8),
                  let obj = try? JSONSerialization.jsonObject(with: data) as? [String: Any] else { continue }
            let msg = obj["msg"] as? String ?? ""
            if msg == "admin API starting", let addr = obj["addr"] as? String {
                adminURL = URL(string: "http://\(addr)/")
            }
            if (obj["level"] as? String) == "ERROR" {
                let detail = (obj["error"] as? String).map { "\(msg): \($0)" } ?? msg
                lastErrorLine = detail
            }
        }
    }

    private func exited(_ proc: Process, code: Int32) {
        guard proc === process else { return }
        process = nil
        adminURL = nil
        log.appendLine("Copilot Model Bridge: copilot-model-bridge exited with status \(code)")
        guard wantRunning else { state = .stopped; return }
        if code == Self.exitPortInUse {
            state = .portInUse(signature?.port ?? 0)
            wantRunning = false
            return
        }
        state = .crashed(lastErrorLine ?? "Server exited with status \(code)")
        onCrash?()
        let delay = backoff.nextDelay(afterUptime: Date().timeIntervalSince(launchedAt))
        restartAt = Date().addingTimeInterval(delay)
        restartTask?.cancel()
        restartTask = Task { [weak self] in
            try? await Task.sleep(for: .seconds(delay))
            guard !Task.isCancelled, let self, self.wantRunning else { return }
            self.restartAt = nil
            self.launch()
        }
    }

    private func terminate() {
        guard let p = process, p.isRunning else { process = nil; return }
        p.terminate() // SIGTERM: graceful shutdown
        let pid = p.processIdentifier
        Task.detached {
            try? await Task.sleep(for: .seconds(10))
            if kill(pid, 0) == 0 { kill(pid, SIGKILL) }
        }
        process = nil
    }

    static func environment(for s: LaunchSignature, token: String, ghPath: String?) -> [String: String] {
        ProxyEnvironment.build(inherited: ProcessInfo.processInfo.environment, port: s.port,
                               logLevel: s.logLevel, defaultModel: s.defaultModel, apiKey: s.apiKey,
                               adminToken: token, ghPath: ghPath)
    }

    static func randomToken() -> String {
        var bytes = [UInt8](repeating: 0, count: 32)
        _ = SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes)
        return Data(bytes).base64EncodedString()
            .replacingOccurrences(of: "+", with: "-").replacingOccurrences(of: "/", with: "_")
            .replacingOccurrences(of: "=", with: "")
    }
}

/// Appends server output to ~/Library/Logs/CopilotModelBridge/server.log, rotating at
/// 5 MB and keeping three old files.
final class LogWriter: @unchecked Sendable {
    let url: URL
    private let queue = DispatchQueue(label: "io.lohmann.copilot-model-bridge.log")
    private var handle: FileHandle?
    private let maxBytes: UInt64 = 5 * 1024 * 1024
    private let keep = 3

    init() {
        let dir = FileManager.default.homeDirectoryForCurrentUser.appending(path: "Library/Logs/CopilotModelBridge")
        try? FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        url = dir.appending(path: "server.log")
    }

    func appendLine(_ line: String) {
        let stamp = ISO8601DateFormatter().string(from: Date())
        append(Data("\(stamp) \(line)\n".utf8))
    }

    func append(_ data: Data) {
        queue.async { [self] in
            if handle == nil { open() }
            handle?.seekToEndOfFile()
            handle?.write(data)
            if let size = try? handle?.offset(), size > maxBytes { rotate() }
        }
    }

    private func open() {
        if !FileManager.default.fileExists(atPath: url.path) {
            FileManager.default.createFile(atPath: url.path, contents: nil, attributes: [.posixPermissions: 0o600])
        }
        handle = try? FileHandle(forWritingTo: url)
    }

    private func rotate() {
        try? handle?.close()
        handle = nil
        let fm = FileManager.default
        for i in stride(from: keep - 1, through: 1, by: -1) {
            let from = url.appendingPathExtension("\(i)"), to = url.appendingPathExtension("\(i + 1)")
            try? fm.removeItem(at: to)
            try? fm.moveItem(at: from, to: to)
        }
        let first = url.appendingPathExtension("1")
        try? fm.removeItem(at: first)
        try? fm.moveItem(at: url, to: first)
        open()
    }
}
