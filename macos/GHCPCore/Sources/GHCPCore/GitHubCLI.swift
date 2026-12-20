import Foundation

/// Finds the GitHub CLI (`gh`), whose login the server uses to call Copilot.
/// Apps launched from Finder get a minimal PATH, so the user's login-shell
/// PATH is consulted too; that covers Homebrew, mise, asdf and nix installs.
public enum GitHubCLI {
    /// Well-known install locations, checked first.
    public static let knownPaths = ["/opt/homebrew/bin/gh", "/usr/local/bin/gh"]

    /// Returns the path of an executable `gh`, or nil when none is found.
    /// `isExecutable` and `loginShellLookup` are injectable for tests.
    public static func locate(
        environment: [String: String] = ProcessInfo.processInfo.environment,
        isExecutable: (String) -> Bool = { FileManager.default.isExecutableFile(atPath: $0) },
        loginShellLookup: () -> String? = { loginShellCommandPath("gh") }
    ) -> String? {
        let pathDirs = (environment["PATH"] ?? "").split(separator: ":").map { "\($0)/gh" }
        for candidate in knownPaths + pathDirs where isExecutable(candidate) {
            return candidate
        }
        if let found = loginShellLookup(), found.hasPrefix("/"), isExecutable(found) {
            return found
        }
        return nil
    }

    /// Resolves `name` with `command -v` in the user's login shell. Returns nil
    /// on failure or after `timeout`, so a slow shell profile can't hang the
    /// app. Output goes to a temporary file rather than a pipe: a background
    /// process started by the profile could otherwise keep the pipe open and
    /// block the read. Blocking; call it off the main thread.
    public static func loginShellCommandPath(_ name: String, timeout: TimeInterval = 5) -> String? {
        let shell = ProcessInfo.processInfo.environment["SHELL"].flatMap { $0.hasPrefix("/") ? $0 : nil } ?? "/bin/zsh"
        let outURL = FileManager.default.temporaryDirectory.appending(path: "ghcp-gh-lookup-\(UUID().uuidString)")
        guard FileManager.default.createFile(atPath: outURL.path, contents: nil),
              let out = try? FileHandle(forWritingTo: outURL) else { return nil }
        defer {
            try? out.close()
            try? FileManager.default.removeItem(at: outURL)
        }
        let p = Process()
        p.executableURL = URL(fileURLWithPath: shell)
        p.arguments = ["-l", "-c", "command -v \(name)"]
        p.standardOutput = out
        p.standardError = FileHandle.nullDevice
        p.standardInput = FileHandle.nullDevice
        do { try p.run() } catch { return nil }
        let deadline = Date().addingTimeInterval(timeout)
        while p.isRunning, Date() < deadline { Thread.sleep(forTimeInterval: 0.05) }
        if p.isRunning { p.terminate(); return nil }
        guard p.terminationStatus == 0, let data = try? Data(contentsOf: outURL) else { return nil }
        // Profiles may print banners; the path is the last line.
        let text = String(decoding: data, as: UTF8.self)
        return text.split(separator: "\n").last.map { $0.trimmingCharacters(in: .whitespaces) }
    }
}
