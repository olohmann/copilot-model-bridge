import Foundation
import Testing
@testable import GHCPCore

@Suite struct SSELineParserTests {
    @Test func singleAndMultiLineEvents() {
        var p = SSELineParser()
        #expect(p.feed(": connected") == nil)
        #expect(p.feed("") == nil)
        #expect(p.feed("data: {\"a\":1}") == nil)
        #expect(p.feed("") == "{\"a\":1}")
        #expect(p.feed("data: line1\r") == nil)
        #expect(p.feed("data:line2") == nil)
        #expect(p.feed("event: ignored") == nil)
        #expect(p.feed("\r") == "line1\nline2")
        #expect(p.feed(": ping") == nil)
        #expect(p.feed("") == nil)
    }
}

@Suite struct RestartBackoffTests {
    @Test func exponentialCappedAndResetAfterStableUptime() {
        var b = RestartBackoff(initial: 1, maximum: 8, stableAfter: 60)
        let delays = (0..<6).map { _ in b.nextDelay(afterUptime: 2) }
        #expect(delays == [1, 2, 4, 8, 8, 8])
        #expect(b.nextDelay(afterUptime: 120) == 1)
        #expect(b.nextDelay(afterUptime: 1) == 2)
        b.reset()
        #expect(b.nextDelay(afterUptime: 1) == 1)
    }
}

@Suite struct AdminJSONTests {
    // Shapes and timestamp precision as emitted by the Go admin API.
    static let status = """
    {"version":"1.1.0","mode":"openai","listen_addr":"127.0.0.1:8080","pid":4242,
     "started_at":"2026-11-30T22:04:10.030046123+01:00","uptime_seconds":61,"parked_sessions":1,"in_flight":2,
     "health":{"checked_at":"2026-11-30T21:05:00Z","cli_version":"1.0.112","protocol_version":3,"authenticated":true,
       "login":"octocat","quota":{"premium_interactions":{"entitlement":300,"used":120,"remaining_percentage":60,
       "unlimited":false,"reset_date":"2026-12-01T00:00:00Z"}},"model_count":26}}
    """
    static let event = """
    {"type":"finished","record":{"id":"ab12","api":"openai","endpoint":"/v1/chat/completions","client":"Raycast",
     "model":"claude-sonnet-5.5","stream":true,"reasoning_effort":"high","tool_calls":["clipboard__copy"],
     "start":"2026-11-30T22:04:10.5+01:00","first_token_ms":420,"duration_ms":3400,"status":200,"outcome":"tool_calls",
     "usage":{"input_tokens":1200,"output_tokens":80,"cache_read_tokens":0,"cache_write_tokens":0,"reasoning_tokens":0,"cost":0}}}
    """

    @Test func decodesStatusWithNanosecondDates() throws {
        let s = try AdminJSON.decoder().decode(ServerStatus.self, from: Data(Self.status.utf8))
        #expect(s.listenAddr == "127.0.0.1:8080")
        #expect(s.health.login == "octocat")
        #expect(s.health.primaryQuota?.name == "premium_interactions")
        #expect(s.health.primaryQuota?.bucket.remainingPercentage == 60)
        #expect(s.startedAt.timeIntervalSince1970 > 1_700_000_000)
    }

    @Test func decodesEvent() throws {
        let e = try AdminJSON.decoder().decode(ActivityEvent.self, from: Data(Self.event.utf8))
        #expect(e.record.outcomeValue == .toolCalls)
        #expect(e.record.toolNames == ["clipboard__copy"])
        #expect(e.record.firstTokenMs == 420)
        #expect(e.record.usage?.totalTokens == 1280)
    }

    @Test func decodesModelCatalog() throws {
        let json = """
        {"object":"list","data":[{"id":"claude-sonnet-5.5","object":"model","created":1,"owned_by":"github-copilot",
         "name":"Claude Sonnet 5.5","context_window":1000000,"supports_vision":true,"supports_reasoning_effort":true},
         {"id":"auto","object":"model","created":1,"owned_by":"github-copilot","supports_vision":false,"supports_reasoning_effort":false}]}
        """
        let models = try AdminJSON.decoder().decode(ModelList.self, from: Data(json.utf8)).data
        #expect(models == [
            CatalogModel(id: "claude-sonnet-5.5", name: "Claude Sonnet 5.5", contextWindow: 1_000_000, supportsVision: true, supportsReasoningEffort: true),
            CatalogModel(id: "auto"),
        ])
    }
}

@Suite struct ActivityLogTests {
    func record(_ id: String, _ offset: TimeInterval, outcome: String = "success") -> RequestRecord {
        RequestRecord(id: id, api: "openai", endpoint: "/v1/chat/completions", client: "curl", model: "m",
                      stream: false, start: Date(timeIntervalSince1970: 1000 + offset), durationMs: 1, outcome: outcome)
    }

    @Test func upsertsNewestFirstAndBounds() {
        var log = ActivityLog(capacity: 3)
        log.replace(with: [record("a", 1), record("b", 3)])
        log.apply(ActivityEvent(type: "started", record: record("c", 2, outcome: "in_flight")))
        #expect(log.records.map(\.id) == ["b", "c", "a"])
        #expect(log.inFlight.map(\.id) == ["c"])
        log.apply(ActivityEvent(type: "finished", record: record("c", 2)))
        #expect(log.records.map(\.id) == ["b", "c", "a"])
        #expect(log.inFlight.isEmpty)
        // A late in-flight update must not reopen the finished record.
        log.apply(ActivityEvent(type: "updated", record: record("c", 2, outcome: "in_flight")))
        #expect(log.inFlight.isEmpty)
        log.apply(ActivityEvent(type: "started", record: record("d", 4)))
        #expect(log.records.map(\.id) == ["d", "b", "c"])
    }
}

@Suite struct RaycastConfigTests {
    static let homelab = """
    # Raycast providers
    providers:
      - id: ghcp
        name: GitHub Copilot SDK
        base_url: https://openai.internal.example/v1
        models:
          # Claude models
          - id: claude-sonnet-5.5
            name: Claude Sonnet 5.5
            context: 1000000

      - id: other
        name: Other
        base_url: https://other.example/v1
        models:
          - id: x
            name: X

    # trailing note
    tools:
      web_search: raycast

    """

    let provider = RaycastConfig.Provider(port: 8080, models: [
        CatalogModel(id: "auto"),
        CatalogModel(id: "claude-sonnet-5.5", name: "Claude Sonnet 5.5", contextWindow: 1_000_000, supportsVision: true, supportsReasoningEffort: true),
    ])

    @Test func insertsIntoExistingListPreservingEverythingElse() throws {
        let out = try RaycastConfig.apply(provider, to: Self.homelab)
        #expect(out.contains("  - id: ghcp-local\n    name: \"GitHub Copilot (local)\"\n    base_url: http://127.0.0.1:8080/v1\n"))
        #expect(try RaycastConfig.remove(from: out) == Self.homelab)
        // Inserted at the end of the providers list, before the trailing top-level content.
        let local = try #require(out.range(of: "- id: ghcp-local"))
        let other = try #require(out.range(of: "- id: other"))
        let tools = try #require(out.range(of: "# trailing note"))
        #expect(other.lowerBound < local.lowerBound && local.lowerBound < tools.lowerBound)
        #expect(try RaycastConfig.managedModelIDs(in: out) == ["auto", "claude-sonnet-5.5"])
    }

    @Test func modelAbilitiesAndNames() throws {
        let block = RaycastConfig.block(for: provider).joined(separator: "\n")
        #expect(block.contains("      - id: auto\n        name: \"Copilot Auto\"\n        abilities:"))
        #expect(!block.contains("id: auto\n        name: \"Copilot Auto\"\n        context"))
        #expect(block.contains("name: \"Claude Sonnet 5.5\"\n        context: 1000000\n"))
        #expect(block.contains("vision:\n            supported: true"))
        #expect(block.contains("tools:\n            supported: true"))
        #expect(block.contains("temperature:\n            supported: false"))
        #expect(!block.contains("api_keys"))
    }

    @Test func reapplyIsIdempotentAndUpdatesOnlyTheBlock() throws {
        let once = try RaycastConfig.apply(provider, to: Self.homelab)
        #expect(try RaycastConfig.apply(provider, to: once) == once)
        #expect(RaycastConfig.isUpToDate(provider, in: once))
        var changed = provider
        changed.port = 9090
        changed.models.removeFirst()
        changed.models.append(CatalogModel(id: "grok-4.7", name: "Grok 4.7", contextWindow: 256_000))
        let twice = try RaycastConfig.apply(changed, to: once)
        #expect(!RaycastConfig.isUpToDate(changed, in: once))
        #expect(twice.contains("base_url: http://127.0.0.1:9090/v1"))
        #expect(try RaycastConfig.remove(from: twice) == Self.homelab)
        let diff = try RaycastConfig.changes(from: once, to: changed)
        #expect(diff.added == ["grok-4.7"] && diff.removed == ["auto"] && diff.changed.isEmpty && diff.providerPresent)
    }

    @Test func changesWhenProviderAbsent() throws {
        let diff = try RaycastConfig.changes(from: Self.homelab, to: provider)
        #expect(diff.added == ["auto", "claude-sonnet-5.5"] && !diff.providerPresent && !diff.isEmpty)
        var abilityChange = provider
        let once = try RaycastConfig.apply(provider, to: Self.homelab)
        abilityChange.models[1].supportsVision = false
        #expect(try RaycastConfig.changes(from: once, to: abilityChange).changed == ["claude-sonnet-5.5"])
    }

    @Test func createsFileFromEmptyAndWithoutProvidersKey() throws {
        let fresh = try RaycastConfig.apply(provider, to: "")
        #expect(fresh.hasPrefix("providers:\n  # >>> ghcp-local"))
        #expect(fresh.hasSuffix("# <<< ghcp-local\n"))
        let noKey = "tools:\n  web_search: raycast\n"
        let out = try RaycastConfig.apply(provider, to: noKey)
        #expect(out.hasPrefix(noKey + "\nproviders:\n"))
    }

    @Test func replacesUnmarkedEntryAndHonoursIndent() throws {
        let text = """
        providers:
            - id: ghcp-local
              name: hand edited
              base_url: http://127.0.0.1:1/v1
            - id: keep
              name: Keep

        """
        let out = try RaycastConfig.apply(provider, to: text)
        #expect(!out.contains("hand edited"))
        #expect(out.contains("    # >>> ghcp-local"))
        #expect(out.contains("    - id: keep\n      name: Keep\n"))
        #expect(try RaycastConfig.managedModelIDs(in: out) == ["auto", "claude-sonnet-5.5"])
    }

    @Test func rejectsLayoutsItCannotEditSafely() {
        #expect(throws: RaycastConfig.ConfigError.self) { try RaycastConfig.apply(provider, to: "providers: []\n") }
        #expect(throws: RaycastConfig.ConfigError.self) { try RaycastConfig.apply(provider, to: "providers:\n\t- id: x\n") }
        #expect(throws: RaycastConfig.ConfigError.self) {
            try RaycastConfig.apply(provider, to: "providers:\n  # >>> ghcp-local\n  - id: ghcp-local\n")
        }
    }

    @Test func apiKeyAndQuoting() {
        var p = provider
        p.apiKey = "k\"ey"
        p.models = [CatalogModel(id: "true", name: "Say \"hi\"")]
        let block = RaycastConfig.block(for: p).joined(separator: "\n")
        #expect(block.contains("api_keys:\n      ghcp-local: \"k\\\"ey\""))
        #expect(block.contains("- id: \"true\""))
        #expect(block.contains("name: \"Say \\\"hi\\\"\""))
    }

    @Test func displayNameFallbacks() {
        #expect(RaycastConfig.displayName(for: CatalogModel(id: "gpt-6.1-sol")) == "GPT 6.1 Sol")
        #expect(RaycastConfig.displayName(for: CatalogModel(id: "claude-haiku-5.5")) == "Claude Haiku 5.5")
        #expect(RaycastConfig.displayName(for: CatalogModel(id: "x", name: " Named ")) == "Named")
        #expect(RaycastConfig.displayName(for: CatalogModel(id: "auto", name: "Auto")) == "Copilot Auto")
    }

    @Test func columnZeroListStaysValid() throws {
        let text = "providers:\n- id: other\n  name: Other\n  models:\n  - id: x\n    name: X\ntools:\n  web_search: raycast\n"
        let out = try RaycastConfig.apply(provider, to: text)
        let lines = out.components(separatedBy: "\n")
        // GHCP's item uses the same column-0 list indent and follows the existing item.
        let local = try #require(lines.firstIndex(of: "- id: ghcp-local"))
        let other = try #require(lines.firstIndex(of: "- id: other"))
        let tools = try #require(lines.firstIndex(of: "tools:"))
        #expect(other < local && local < tools)
        #expect(lines[local + 1] == "  name: \"GitHub Copilot (local)\"")
        #expect(try RaycastConfig.remove(from: out) == text)
        #expect(try RaycastConfig.managedModelIDs(in: out) == ["auto", "claude-sonnet-5.5"])
    }

    @Test func masksEveryProvidersAPIKeys() {
        let text = """
        providers:
          - id: a
            api_keys:
              a: "sk-secret-one" # comment
            models: []
          - id: b
            api_keys:
              b: sk-secret-two
        """
        #expect(RaycastConfig.apiKeyValues(in: text) == ["sk-secret-one", "sk-secret-two"])
        let diff = [LineDiff.Line(id: 0, kind: .context, text: "      a: \"sk-secret-one\""),
                    LineDiff.Line(id: 1, kind: .removed, text: "      ghcp-local: \"old-key-123\"")]
        let masked = RaycastConfig.maskSecrets(diff, from: [text, "  api_keys:\n    ghcp-local: \"old-key-123\"\n"])
        #expect(masked.map(\.text) == ["      a: \"••••••\"", "      ghcp-local: \"••••••\""])
    }

    @Test func removeWhenAbsentIsNoOp() throws {
        #expect(try RaycastConfig.remove(from: Self.homelab) == Self.homelab)
        #expect(try RaycastConfig.managedModelIDs(in: Self.homelab) == nil)
    }

    @Test func snippetIsStandalone() {
        #expect(RaycastConfig.snippet(for: provider).hasPrefix("providers:\n  # >>> ghcp-local"))
    }
}

@Suite struct LineDiffTests {
    @Test func showsChangesWithContext() {
        let old = (1...20).map { "line \($0)" }.joined(separator: "\n") + "\n"
        let new = old.replacingOccurrences(of: "line 10\n", with: "line ten\n")
        let diff = LineDiff.compute(old: old, new: new, context: 1)
        #expect(diff.map(\.kind) == [.context, .removed, .added, .context])
        #expect(diff[1].text == "line 10" && diff[2].text == "line ten")
        #expect(LineDiff.compute(old: old, new: old).isEmpty)
    }
}

@Suite struct RaycastConfigFileTests {
    func tempFile() throws -> RaycastConfigFile {
        let dir = FileManager.default.temporaryDirectory.appending(path: "ghcp-tests-\(UUID().uuidString)/ai")
        return RaycastConfigFile(url: dir.appending(path: "providers.yaml"))
    }

    @Test func createsNewFileWithoutBackup() throws {
        let f = try tempFile()
        #expect(try f.read() == "")
        let backup = try f.write("providers:\n", expecting: "")
        #expect(backup == nil)
        #expect(try f.read() == "providers:\n")
        let perms = try FileManager.default.attributesOfItem(atPath: f.url.path)[.posixPermissions] as? NSNumber
        #expect(perms?.intValue == 0o600)
    }

    @Test func backsUpPreservesPermissionsAndDetectsConflicts() throws {
        let f = try tempFile()
        try FileManager.default.createDirectory(at: f.url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try Data("original\n".utf8).write(to: f.url)
        try FileManager.default.setAttributes([.posixPermissions: 0o640], ofItemAtPath: f.url.path)

        #expect(throws: RaycastConfigFile.WriteError.changedOnDisk) { try f.write("new\n", expecting: "stale\n") }
        #expect(try f.read() == "original\n")

        let backup = try #require(try f.write("new\n", expecting: "original\n"))
        #expect(try String(contentsOf: backup, encoding: .utf8) == "original\n")
        #expect(try f.read() == "new\n")
        let perms = try FileManager.default.attributesOfItem(atPath: f.url.path)[.posixPermissions] as? NSNumber
        #expect(perms?.intValue == 0o640)
        let leftovers = try FileManager.default.contentsOfDirectory(atPath: f.url.deletingLastPathComponent().path)
            .filter { $0.hasPrefix(".providers.yaml.ghcp-") }
        #expect(leftovers.isEmpty)
    }

    @Test func keepsOnlyTheNewestBackups() throws {
        let f = try tempFile()
        let dir = f.url.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let own = "providers.yaml.backup.ghcp.mine"
        try Data().write(to: dir.appending(path: own))
        try f.write("0", expecting: "")
        for i in 1...7 {
            try f.write("\(i)", expecting: "\(i - 1)", now: Date(timeIntervalSince1970: Double(i) * 86400))
        }
        let names = try FileManager.default.contentsOfDirectory(atPath: dir.path).filter { $0.contains(".backup.") }.sorted()
        #expect(names.count == 6 && names.contains(own))
        #expect(names.first == "providers.yaml.backup.ghcp.1970-01-04T000000Z")
    }
}

@Suite struct AppBundleCheckTests {
    @Test func onlyInstalledAppBundlesQualify() {
        let id = "io.lohmann.copilot-model-bridge"
        #expect(AppBundleCheck.isProperBundle(path: "/Applications/Copilot Model Bridge.app", bundleID: id))
        #expect(AppBundleCheck.isProperBundle(path: "/Users/me/dev/repo/macos/build/Copilot Model Bridge.app/", bundleID: id))
        #expect(!AppBundleCheck.isProperBundle(path: "/Applications/Copilot Model Bridge.app", bundleID: nil))
        #expect(!AppBundleCheck.isProperBundle(path: "/Applications/Copilot Model Bridge.app", bundleID: ""))
        #expect(!AppBundleCheck.isProperBundle(path: "/usr/local/bin", bundleID: id))
        #expect(!AppBundleCheck.isProperBundle(
            path: "/Users/me/Library/Developer/Xcode/DerivedData/GHCP-abc/Build/Products/Debug/Copilot Model Bridge.app", bundleID: id))
        #expect(!AppBundleCheck.isProperBundle(
            path: "/Users/me/dev/repo/macos/build/dd/Build/Products/Debug/Copilot Model Bridge.app", bundleID: id))
    }
}

@Suite struct UpdateChannelsTests {
    @Test func betasFollowThePreReleaseBuildUntilTheUserChooses() {
        #expect(UpdateChannels.includesBetas(appVersion: "2.0.0-beta.4", userChoice: nil))
        #expect(!UpdateChannels.includesBetas(appVersion: "2.0.0", userChoice: nil))
        #expect(!UpdateChannels.includesBetas(appVersion: "2.0.0-beta.4", userChoice: false))
        #expect(UpdateChannels.includesBetas(appVersion: "2.0.0", userChoice: true))
        #expect(UpdateChannels.allowed(includeBetas: true) == ["beta"])
        #expect(UpdateChannels.allowed(includeBetas: false).isEmpty)
    }
}

@Suite struct ProxyEnvironmentTests {
    @Test func loopbackAdminAndNoInheritedTokens() {
        let env = ProxyEnvironment.build(
            inherited: ["HOME": "/Users/me", "PATH": "/usr/bin", "GITHUB_TOKEN": "ghp_x", "GH_TOKEN": "y",
                        "COPILOT_GITHUB_TOKEN": "z", "API_KEY": "leak", "HTTP_PROXY": "http://p"],
            port: 8080, logLevel: "info", defaultModel: "", apiKey: "",
            adminToken: "tok", ghPath: "/opt/homebrew/bin/gh")
        #expect(env["HOST"] == "127.0.0.1" && env["PORT"] == "8080" && env["ADMIN_ADDR"] == "127.0.0.1:0")
        #expect(env["ADMIN_TOKEN"] == "tok" && env["GH_PATH"] == "/opt/homebrew/bin/gh" && env["COPILOT_CLI_PATH"] == nil)
        #expect(env["HOME"] == "/Users/me" && env["EXIT_WITH_PARENT"] == "true")
        for leaked in ["GITHUB_TOKEN", "GH_TOKEN", "COPILOT_GITHUB_TOKEN", "API_KEY", "HTTP_PROXY", "DEFAULT_MODEL", "MODE"] {
            #expect(env[leaked] == nil, "\(leaked) must not be passed through")
        }
        let withKey = ProxyEnvironment.build(inherited: [:], port: 1, logLevel: "debug",
                                             defaultModel: "gpt-6-sol", apiKey: "k", adminToken: "t", ghPath: nil)
        #expect(withKey["API_KEY"] == "k" && withKey["DEFAULT_MODEL"] == "gpt-6-sol" && withKey["PATH"] != nil)
        #expect(withKey["GH_PATH"] == nil)
    }
}

@Suite struct GitHubCLITests {
    @Test func prefersKnownPathsThenPathThenLoginShell() {
        var shellAsked = false
        let homebrew = GitHubCLI.locate(environment: ["PATH": "/usr/bin"],
                                        isExecutable: { $0 == "/opt/homebrew/bin/gh" },
                                        loginShellLookup: { shellAsked = true; return nil })
        #expect(homebrew == "/opt/homebrew/bin/gh" && !shellAsked)

        let onPath = GitHubCLI.locate(environment: ["PATH": "/usr/bin:/custom/bin"],
                                      isExecutable: { $0 == "/custom/bin/gh" }, loginShellLookup: { nil })
        #expect(onPath == "/custom/bin/gh")

        let mise = "/Users/me/.local/share/mise/installs/gh/2.0/bin/gh"
        let fromShell = GitHubCLI.locate(environment: ["PATH": "/usr/bin"],
                                         isExecutable: { $0 == mise }, loginShellLookup: { mise })
        #expect(fromShell == mise)
    }

    @Test func missingOrBogusShellAnswerIsNil() {
        #expect(GitHubCLI.locate(environment: [:], isExecutable: { _ in false }, loginShellLookup: { nil }) == nil)
        // An alias or function name from the shell is not an executable path.
        #expect(GitHubCLI.locate(environment: [:], isExecutable: { (_: String) in true }, loginShellLookup: { "gh" })
                == "/opt/homebrew/bin/gh")
        #expect(GitHubCLI.locate(environment: [:], isExecutable: { $0 == "gh" }, loginShellLookup: { "gh" }) == nil)
    }

    @Test func loginShellFindsSystemCommand() {
        #expect(GitHubCLI.loginShellCommandPath("ls") == "/bin/ls")
    }
}

/// Serves canned admin responses and records the Authorization header.
final class StubProtocol: URLProtocol, @unchecked Sendable {
    nonisolated(unsafe) static var routes: [String: (Int, String)] = [:]
    nonisolated(unsafe) static var lastAuthorization: String?

    override class func canInit(with request: URLRequest) -> Bool { true }
    override class func canonicalRequest(for request: URLRequest) -> URLRequest { request }
    override func startLoading() {
        Self.lastAuthorization = request.value(forHTTPHeaderField: "Authorization")
        let path = request.url!.path + (request.url!.query.map { "?\($0)" } ?? "")
        let (code, body) = Self.routes[path] ?? (404, #"{"error":"not found"}"#)
        let resp = HTTPURLResponse(url: request.url!, statusCode: code, httpVersion: "HTTP/1.1",
                                   headerFields: ["Content-Type": path.hasSuffix("events") ? "text/event-stream" : "application/json"])!
        client?.urlProtocol(self, didReceive: resp, cacheStoragePolicy: .notAllowed)
        client?.urlProtocol(self, didLoad: Data(body.utf8))
        client?.urlProtocolDidFinishLoading(self)
    }
    override func stopLoading() {}
}

@Suite(.serialized) struct AdminClientTests {
    func client() -> AdminClient {
        let config = URLSessionConfiguration.ephemeral
        config.protocolClasses = [StubProtocol.self]
        return AdminClient(baseURL: URL(string: "http://127.0.0.1:5555/")!, token: "tok", session: URLSession(configuration: config))
    }

    @Test func sendsTokenAndDecodesResponses() async throws {
        StubProtocol.routes = [
            "/admin/v1/status": (200, AdminJSONTests.status),
            "/admin/v1/requests?limit=500": (200, #"{"requests":[]}"#),
        ]
        let s = try await client().status()
        #expect(s.health.login == "octocat")
        #expect(StubProtocol.lastAuthorization == "Bearer tok")
        #expect(try await client().requests().isEmpty)
    }

    @Test func surfacesHTTPErrors() async {
        StubProtocol.routes = ["/admin/v1/stats": (401, #"{"error":"invalid or missing admin token"}"#)]
        await #expect(throws: AdminClientError.self) { try await client().stats() }
    }

    @Test func streamsEvents() async throws {
        let line = AdminJSONTests.event.replacingOccurrences(of: "\n", with: "")
        StubProtocol.routes = ["/admin/v1/events": (200, ": connected\n\ndata: \(line)\n\n: ping\n\ndata: \(line)\n\n")]
        var received: [ActivityEvent] = []
        for try await e in client().events() { received.append(e) }
        #expect(received.count == 2 && received[0].record.client == "Raycast")
    }
}

@Suite struct GitHubCLIShellTests {
    /// A background process started by the shell keeps stdout open; the lookup
    /// must still return promptly.
    @Test func backgroundProcessDoesNotBlockLookup() {
        let start = Date()
        let result = GitHubCLI.loginShellCommandPath("ls; (sleep 30 &)", timeout: 5)
        #expect(Date().timeIntervalSince(start) < 5)
        #expect(result == "/bin/ls")
    }
}

@Suite struct ModelCatalogTests {
    // As emitted by GET /admin/v1/models.
    static let snapshot = """
    {"models":[{"id":"gpt-6-sol","name":"GPT-6 Sol","vendor":"OpenAI","version":"gpt-6-sol-2026-11","preview":false,
      "status":"available","api":"responses","endpoints":["/responses"],"context_window":1000000,"max_output_tokens":128000,
      "vision":true,"tools":true,"parallel_tool_calls":true,"structured_outputs":true,"files":true,
      "reasoning_efforts":["low","high"],"first_seen":"2026-12-05T09:00:00.123456789Z"}],
     "changes":[{"time":"2026-12-05T12:00:00Z","model":"gpt-6-sol","name":"GPT-6 Sol","change":"added","status":"available"}]}
    """

    @Test func decodesSnapshot() throws {
        let s = try AdminJSON.decoder().decode(ModelCatalogSnapshot.self, from: Data(Self.snapshot.utf8))
        #expect(s.error == nil && s.models.count == 1 && s.changes.first?.change == "added")
        let m = s.models[0]
        #expect(m.contextWindow == 1_000_000 && m.maxPromptTokens == nil && m.reasoningEfforts == ["low", "high"] && m.isAvailable)
    }

    /// Servers up to 2.0.0-beta.4 sent null for models Copilot lists without
    /// endpoints; one such model must not make the whole catalog unreadable.
    @Test func decodesModelsWithNullOrMissingLists() throws {
        let json = """
        {"models":[{"id":"gpt-4o","name":"GPT-4o","vendor":"Azure OpenAI","preview":false,"status":"hidden",
          "endpoints":null,"vision":false,"tools":true,"parallel_tool_calls":false,"structured_outputs":false,
          "files":false,"first_seen":"2026-12-20T16:41:03.211026+01:00"}],"changes":[]}
        """
        let s = try AdminJSON.decoder().decode(ModelCatalogSnapshot.self, from: Data(json.utf8))
        let m = try #require(s.models.first)
        #expect(m.id == "gpt-4o" && m.endpoints.isEmpty && m.reasoningEfforts.isEmpty && m.tools && !m.isAvailable)
    }

    final class MemoryStore: ModelTrackerStore {
        var data: Data?
        func load() -> Data? { data }
        func save(_ data: Data) { self.data = data }
    }

    @Test func trackerBaselineAdditionsRemovalsAndPersistence() {
        let store = MemoryStore()
        let t0 = Date(timeIntervalSince1970: 1_800_000_000)
        let a = CopilotModel(id: "a", name: "A"), b = CopilotModel(id: "b", name: "B")
        var tracker = ModelChangeTracker(store: store)
        #expect(tracker.update([a, b], now: t0).isEmpty, "the first catalog is the baseline")
        #expect(!tracker.isNew("a", now: t0) && tracker.firstSeen("a") == nil)

        let c = CopilotModel(id: "c", name: "C", status: "disabled")
        let hidden = CopilotModel(id: "h", name: "H", status: "hidden")
        let t1 = t0.addingTimeInterval(3600)
        var reloaded = ModelChangeTracker(store: store)
        let diff = reloaded.update([a, c, hidden], now: t1)
        #expect(diff.added.map(\.id) == ["c", "h"] && diff.removed.map(\.id) == ["b"])
        #expect(reloaded.isNew("c", now: t1) && reloaded.firstSeen("c") == t1)
        #expect(!reloaded.isNew("c", now: t1.addingTimeInterval(ModelChangeTracker.newPeriod)))
        #expect(reloaded.recentlyRemoved(now: t1).map(\.id) == ["b"])
        #expect(reloaded.recentlyRemoved(now: t1.addingTimeInterval(ModelChangeTracker.removedPeriod + 1)).isEmpty)

        let note = diff.notification
        #expect(note?.title == "Copilot models changed")
        #expect(note?.body == "New: C (enable it in your Copilot settings)\nRemoved: B", "hidden models are not announced")

        // A model that comes back is no longer listed as removed.
        var again = ModelChangeTracker(store: store)
        #expect(again.update([a, b, c, hidden], now: t1.addingTimeInterval(60)).added.map(\.id) == ["b"])
        #expect(again.recentlyRemoved(now: t1).isEmpty)
    }

    @Test func notificationTitles() {
        var d = ModelChangeTracker.Diff()
        #expect(d.notification == nil)
        d.added = [CopilotModel(id: "h", name: "H", status: "hidden")]
        #expect(d.notification == nil)
        d.added.append(CopilotModel(id: "x", name: "X"))
        #expect(d.notification?.title == "New Copilot model: X" && d.notification?.body == "New: X")
    }
}

@Suite struct ClaudeCodeConfigTests {
    let s = ClaudeCodeConfig.Settings(port: 8080, apiKey: nil)

    @Test func createsSettingsFile() throws {
        let out = try ClaudeCodeConfig.apply(s, to: "")
        #expect(out == """
        {
          "env": {
            "ANTHROPIC_BASE_URL": "http://127.0.0.1:8080",
            "ANTHROPIC_AUTH_TOKEN": "copilot-model-bridge"
          }
        }

        """)
        #expect(ClaudeCodeConfig.isUpToDate(s, in: out) && ClaudeCodeConfig.isPresent(in: out))
        #expect(try ClaudeCodeConfig.remove(from: out) == "{}\n")
    }

    @Test func editsOnlyItsKeysAndRestoresTheFile() throws {
        let original = """
        {
            "model": "opus",
            "permissions": {"allow": ["Bash(git:*)"], "note": "a } brace and \\"quotes\\""},
            "env": {
                "DISABLE_TELEMETRY": "1"
            }
        }

        """
        let applied = try ClaudeCodeConfig.apply(s, to: original)
        #expect(applied == """
        {
            "model": "opus",
            "permissions": {"allow": ["Bash(git:*)"], "note": "a } brace and \\"quotes\\""},
            "env": {
                "DISABLE_TELEMETRY": "1",
                "ANTHROPIC_BASE_URL": "http://127.0.0.1:8080",
                "ANTHROPIC_AUTH_TOKEN": "copilot-model-bridge"
            }
        }

        """)
        #expect(try ClaudeCodeConfig.apply(s, to: applied) == applied)
        let keyed = try ClaudeCodeConfig.apply(.init(port: 9090, apiKey: "k\"1"), to: applied)
        #expect(keyed.contains(#""ANTHROPIC_BASE_URL": "http://127.0.0.1:9090","#) && keyed.contains(#""ANTHROPIC_AUTH_TOKEN": "k\"1""#))
        #expect(!ClaudeCodeConfig.isUpToDate(s, in: keyed))
        #expect(try ClaudeCodeConfig.remove(from: keyed) == original)

        let noEnv = "{\n  \"model\": \"opus\"\n}\n"
        let added = try ClaudeCodeConfig.apply(s, to: noEnv)
        #expect(added.contains("  \"env\": {\n    \"ANTHROPIC_BASE_URL\""))
        #expect(try ClaudeCodeConfig.remove(from: added) == noEnv)
    }

    @Test func rejectsWhatItCannotEditSafely() {
        #expect(throws: (any Error).self) { try ClaudeCodeConfig.apply(s, to: "{ not json") }
        #expect(throws: (any Error).self) { try ClaudeCodeConfig.apply(s, to: "{\"env\": \"x\"}") }
        #expect(throws: (any Error).self) { try ClaudeCodeConfig.apply(s, to: "[1]") }
    }
}

@Suite struct CodexConfigTests {
    let s = CodexConfig.Settings(port: 8080, apiKey: nil, model: "gpt-5.3-codex")

    @Test func ownsItsProfileFile() throws {
        let text = try CodexConfig.apply(s, to: "")
        #expect(text == """
        # Copilot Model Bridge profile for Codex: codex --profile copilot
        # Written by the Copilot Model Bridge app, which replaces this file when settings change.
        model_provider = "copilot-model-bridge"
        model = "gpt-5.3-codex"

        [model_providers.copilot-model-bridge]
        name = "Copilot Model Bridge"
        base_url = "http://127.0.0.1:8080/v1"
        wire_api = "responses"

        """)
        #expect(CodexConfig.isPresent(in: text) && CodexConfig.isUpToDate(s, in: text))
        let keyed = try CodexConfig.apply(.init(port: 8080, apiKey: "se\"cret", model: "gpt-6-sol"), to: text)
        #expect(keyed.contains(#"http_headers = { Authorization = "Bearer se\"cret" }"#) && !CodexConfig.isUpToDate(s, in: keyed))
        #expect(throws: (any Error).self) { try CodexConfig.apply(s, to: "model = \"mine\"\n") }
        #expect(CodexConfig.defaultURL.lastPathComponent == "copilot.config.toml")
    }

    @Test func deletesOnlyAnUnchangedFile() throws {
        let dir = FileManager.default.temporaryDirectory.appending(path: "codex-\(UUID().uuidString)")
        defer { try? FileManager.default.removeItem(at: dir) }
        let f = RaycastConfigFile(url: dir.appending(path: "copilot.config.toml"))
        try f.write("a\n", expecting: "")
        #expect(throws: RaycastConfigFile.WriteError.changedOnDisk) { try f.delete(expecting: "b\n") }
        let backup = try f.delete(expecting: "a\n")
        #expect(try f.read() == "" && backup.map { try? String(contentsOf: $0, encoding: .utf8) } == "a\n")
    }

    @Test func prefersCodexModels() {
        let models = [CopilotModel(id: "claude-x", name: "C", endpoints: ["/v1/messages"]),
                      CopilotModel(id: "gpt-6-sol", name: "G", endpoints: ["/responses"]),
                      CopilotModel(id: "gpt-5.3-codex", name: "X", endpoints: ["/responses"]),
                      CopilotModel(id: "gpt-5.10-codex", name: "Y", status: "disabled", endpoints: ["/responses"])]
        #expect(CodexConfig.preferredModel(from: models) == "gpt-5.3-codex")
        #expect(CodexConfig.preferredModel(from: Array(models.prefix(2))) == "gpt-6-sol")
        #expect(CodexConfig.preferredModel(from: [models[0]]) == nil)
    }
}
