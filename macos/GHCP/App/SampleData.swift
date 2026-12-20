import Foundation
import GHCPCore

/// Hidden launch mode for marketing screenshots:
/// `Copilot Model Bridge --render-screenshots <outputDir>` renders the real
/// views with made-up sample data and exits, without starting the server,
/// the updater, notifications or any network access.
enum ScreenshotMode {
    static let flag = "--render-screenshots"

    static var isActive: Bool { CommandLine.arguments.contains(flag) }

    static var outputDirectory: URL? {
        let args = CommandLine.arguments
        guard let i = args.firstIndex(of: flag), i + 1 < args.count else { return nil }
        return URL(filePath: args[i + 1], directoryHint: .isDirectory).standardizedFileURL
    }
}

/// Plausible, entirely fictional data for screenshots. No real user data.
struct SampleData {
    var status: ServerStatus
    var stats: ActivityStats
    var records: [RequestRecord]
    var catalog: [CatalogModel]
    var models: ModelCatalogSnapshot
    var modelTracker: ModelChangeTracker

    static func make(now: Date = Date()) -> SampleData {
        let (models, tracker) = modelCatalog(now)
        return SampleData(status: decode(status(now)), stats: decode(stats(now)),
                          records: records(now).map { decode($0) }, catalog: catalog, models: models, modelTracker: tracker)
    }

    // MARK: Server and account

    private static func status(_ now: Date) -> [String: Any] {
        let startedAt = now.addingTimeInterval(-(3 * 3600 + 12 * 60))
        var reset = Calendar.current.dateComponents([.year, .month], from: now)
        reset.month = (reset.month ?? 1) + 1
        reset.day = 1
        let resetDate = Calendar.current.date(from: reset) ?? now
        return [
            "version": "1.1.0", "listen_addr": "127.0.0.1:8080", "pid": 48213,
            "started_at": iso(startedAt), "uptime_seconds": Int(now.timeIntervalSince(startedAt)),
            "parked_sessions": 0, "in_flight": 1,
            "health": [
                "checked_at": iso(now.addingTimeInterval(-42)),
                "authenticated": true, "login": "octocat", "auth_type": "gh auth token", "host": "api.githubcopilot.com",
                "model_count": catalog.count,
                "quota": [
                    "premium_interactions": ["entitlement": 300, "used": 87, "remaining_percentage": 71.0,
                                             "unlimited": false, "overage": 0, "reset_date": iso(resetDate)],
                    "chat": ["entitlement": 0, "used": 0, "remaining_percentage": 100.0, "unlimited": true],
                    "completions": ["entitlement": 0, "used": 0, "remaining_percentage": 100.0, "unlimited": true],
                ] as [String: Any],
            ] as [String: Any],
        ]
    }

    // MARK: Activity

    private static func usage(_ input: Int, _ output: Int, cached: Int = 0, reasoning: Int = 0) -> [String: Any] {
        ["input_tokens": input, "output_tokens": output, "cache_read_tokens": cached,
         "cache_write_tokens": 0, "reasoning_tokens": reasoning, "cost": 0]
    }

    private static func stats(_ now: Date) -> [String: Any] {
        func model(_ name: String, _ requests: Int, _ errors: Int, _ tools: Int, _ p50: Int, _ p95: Int,
                   _ input: Int, _ output: Int, lastUsed: TimeInterval) -> [String: Any] {
            ["model": name, "requests": requests, "errors": errors, "tool_calls": tools, "p50_ms": p50, "p95_ms": p95,
             "usage": usage(input, output), "last_used": iso(now.addingTimeInterval(-lastUsed))]
        }
        return [
            "since": iso(now.addingTimeInterval(-(3 * 3600 + 12 * 60))),
            "requests": 142, "errors": 2, "in_flight": 1, "dropped_events": 0,
            "usage": usage(612_400, 88_900),
            "models": [
                model("claude-sonnet-5.5", 61, 0, 14, 2_840, 9_610, 341_200, 41_800, lastUsed: 38),
                model("gpt-6.1-sol", 37, 2, 3, 4_920, 12_380, 148_900, 29_300, lastUsed: 290),
                model("gemini-4-carbon", 24, 0, 9, 2_110, 6_270, 96_500, 12_100, lastUsed: 240),
                model("claude-haiku-5.5", 20, 0, 0, 740, 1_620, 25_800, 5_700, lastUsed: 180),
            ],
            "clients": ["Raycast": 78, "OpenAI Python": 39, "curl": 14, "Ollama client": 11],
        ]
    }

    private static func records(_ now: Date) -> [[String: Any]] {
        var n = 0
        func record(_ ago: TimeInterval, _ client: String, _ model: String, outcome: String, duration: Int,
                    ttft: Int? = nil, stream: Bool = true, tools: [String] = [], resume: Bool = false,
                    effort: String? = nil, attachments: Int = 0, status: Int? = 200,
                    error: (type: String, message: String)? = nil, usage u: [String: Any]? = nil) -> [String: Any] {
            n += 1
            var r: [String: Any] = [
                "id": String(format: "5e1c%04x9a3b%04x", n * 7919 % 65536, n * 104_729 % 65536),
                "api": "openai", "endpoint": "/v1/chat/completions", "client": client, "model": model,
                "stream": stream, "start": iso(now.addingTimeInterval(-ago)), "duration_ms": duration, "outcome": outcome,
            ]
            if let ttft { r["first_token_ms"] = ttft }
            if !tools.isEmpty { r["tool_calls"] = tools }
            if resume { r["tool_resume"] = true }
            if let effort { r["reasoning_effort"] = effort }
            if attachments > 0 { r["attachments"] = attachments }
            if let status { r["status"] = status }
            if let error { r["error_type"] = error.type; r["error_message"] = error.message }
            if let u { r["usage"] = u }
            return r
        }
        return [
            record(4, "Raycast", "claude-sonnet-5.5", outcome: "in_flight", duration: 3_820, ttft: 710, status: nil),
            record(38, "Raycast", "claude-sonnet-5.5", outcome: "tool_calls", duration: 2_930, ttft: 640,
                   tools: ["clipboard__copy-to-clipboard"], usage: usage(4_820, 212, cached: 3_900)),
            record(71, "Raycast", "claude-sonnet-5.5", outcome: "success", duration: 3_410, ttft: 820,
                   resume: true, usage: usage(5_104, 386, cached: 4_700)),
            record(132, "OpenAI Python", "gpt-6.1-sol", outcome: "success", duration: 6_240, stream: false,
                   effort: "medium", usage: usage(1_240, 918, reasoning: 512)),
            record(185, "curl", "claude-haiku-5.5", outcome: "success", duration: 820, ttft: 310, usage: usage(42, 118)),
            record(244, "Raycast", "gemini-4-carbon", outcome: "tool_calls", duration: 4_110, ttft: 1_020,
                   tools: ["browser__browser-act", "browser__get-current-browser-tab"], usage: usage(6_310, 174)),
            record(291, "OpenAI Python", "gpt-6.1-sol", outcome: "error", duration: 240, stream: false, status: 429,
                   error: ("rate_limit", "rate limit exceeded — retry in 20s")),
            record(426, "Ollama client", "claude-haiku-5.5", outcome: "success", duration: 1_090, ttft: 360,
                   usage: usage(388, 241)),
            record(547, "Raycast", "gemini-4-carbon", outcome: "success", duration: 2_680, ttft: 930,
                   attachments: 1, usage: usage(2_960, 402)),
            record(731, "OpenAI Python", "claude-sonnet-5.5", outcome: "success", duration: 14_820, ttft: 1_140,
                   usage: usage(8_210, 2_090, cached: 6_400)),
            record(968, "curl", "gpt-6.1-sol", outcome: "success", duration: 2_310, ttft: 880, usage: usage(96, 264)),
            record(1_204, "Ollama client", "claude-haiku-5.5", outcome: "success", duration: 760, ttft: 290,
                   usage: usage(512, 133)),
            record(1_517, "Raycast", "claude-sonnet-5.5", outcome: "success", duration: 5_260, ttft: 760,
                   usage: usage(3_870, 655, cached: 2_100)),
        ]
    }

    // MARK: Catalog

    static let catalog: [CatalogModel] = [
        ("claude-haiku-4.5", "Claude Haiku 4.5", 200_000), ("claude-haiku-5.5", "Claude Haiku 5.5", 200_000),
        ("claude-opus-5.5", "Claude Opus 5.5", 200_000), ("claude-sonnet-5", "Claude Sonnet 5", 200_000),
        ("claude-sonnet-5.5", "Claude Sonnet 5.5", 1_000_000), ("gemini-3.8-flash", "Gemini 3.8 Flash", 1_000_000),
        ("gemini-4-argon", "Gemini 4 Argon", 1_000_000), ("gemini-4-carbon", "Gemini 4 Carbon", 1_000_000),
        ("gemini-4-hydrogen", "Gemini 4 Hydrogen", 1_000_000), ("gemini-4-neon", "Gemini 4 Neon", 1_000_000),
        ("gpt-5.3-codex", "GPT-5.3 Codex", 400_000), ("gpt-5.6-luna", "GPT-5.6 Luna", 400_000),
        ("gpt-5.6-sol", "GPT-5.6 Sol", 400_000), ("gpt-5.6-sol-fast", "GPT-5.6 Sol Fast", 400_000),
        ("gpt-6-astra", "GPT-6 Astra", 400_000), ("gpt-6-luna", "GPT-6 Luna", 400_000),
        ("gpt-6-sol", "GPT-6 Sol", 400_000), ("gpt-6.1-sol", "GPT-6.1 Sol", 1_000_000),
        ("gpt-6.1-terra", "GPT-6.1 Terra", 1_000_000), ("gpt-6.2-astra", "GPT-6.2 Astra", 1_000_000),
        ("gpt-6.2-sol", "GPT-6.2 Sol", 1_000_000), ("grok-4.6", "Grok 4.6", 256_000),
        ("grok-4.7", "Grok 4.7", 256_000), ("mai-code-1.1-flash", "MAI Code 1.1 Flash", 128_000),
        ("mai-code-2", "MAI Code 2", 256_000), ("mai-code-2-flash", "MAI Code 2 Flash", 256_000),
    ].map { id, name, context in
        CatalogModel(id: id, name: name, contextWindow: context, supportsVision: !id.hasPrefix("mai-"),
                     supportsReasoningEffort: id.hasPrefix("gpt-") || id.hasPrefix("claude-opus"))
    }

    /// The full catalog as the admin API reports it, with one model added
    /// two days ago and one retired yesterday.
    private static func modelCatalog(_ now: Date) -> (ModelCatalogSnapshot, ModelChangeTracker) {
        let started = now.addingTimeInterval(-3 * 86400)
        var models = catalog.map { m in
            let vendor = m.id.hasPrefix("claude") ? "Anthropic" : m.id.hasPrefix("gemini") ? "Google"
                : m.id.hasPrefix("grok") ? "xAI" : m.id.hasPrefix("mai") ? "Microsoft" : "OpenAI"
            let responsesOnly = m.id.hasPrefix("gpt") || m.id.hasPrefix("grok")
            return CopilotModel(id: m.id, name: m.name ?? m.id, vendor: vendor,
                                api: responsesOnly ? "responses" : "chat_completions",
                                endpoints: responsesOnly ? ["/responses"] : ["/chat/completions"],
                                contextWindow: m.contextWindow, maxOutputTokens: m.id.hasPrefix("gemini") ? 64_000 : 128_000,
                                vision: m.supportsVision, tools: true, parallelToolCalls: true,
                                structuredOutputs: !m.id.hasPrefix("gemini"), files: !m.id.hasPrefix("gemini"),
                                reasoningEfforts: m.supportsReasoningEffort ? ["low", "medium", "high"] : [],
                                firstSeen: started)
        }
        models += [
            CopilotModel(id: "gpt-6-sol-2026-08-14", name: "GPT-6 Sol (pinned)", vendor: "OpenAI", status: "hidden",
                         api: "responses", endpoints: ["/responses"], contextWindow: 400_000, maxOutputTokens: 128_000,
                         tools: true, firstSeen: started),
            CopilotModel(id: "grok-5-preview", name: "Grok 5 (Preview)", vendor: "xAI", status: "disabled", preview: true,
                         api: "responses", endpoints: ["/responses"], contextWindow: 256_000, maxOutputTokens: 64_000,
                         tools: true, firstSeen: started),
        ]
        let store = MemoryTrackerStore()
        var tracker = ModelChangeTracker(store: store)
        let added = "claude-opus-5.5"
        let retired = CopilotModel(id: "gpt-5.2-sol", name: "GPT-5.2 Sol")
        _ = tracker.update(models.filter { $0.id != added } + [retired], now: started)
        _ = tracker.update(models.filter { $0.id != added }, now: now.addingTimeInterval(-86400))
        _ = tracker.update(models, now: now.addingTimeInterval(-2 * 86400))
        return (ModelCatalogSnapshot(models: models), tracker)
    }

    // MARK: JSON

    private static func iso(_ d: Date) -> String {
        let f = ISO8601DateFormatter()
        f.formatOptions = [.withInternetDateTime, .withFractionalSeconds]
        return f.string(from: d)
    }

    /// GHCPCore's models only expose decoding, so sample values go through
    /// the same JSON path as the live admin API.
    private static func decode<T: Decodable>(_ object: [String: Any]) -> T {
        do {
            let data = try JSONSerialization.data(withJSONObject: object)
            return try AdminJSON.decoder().decode(T.self, from: data)
        } catch {
            fatalError("invalid sample \(T.self): \(error)")
        }
    }
}

/// Tracker state for screenshots, kept in memory only.
final class MemoryTrackerStore: ModelTrackerStore {
    private var data: Data?
    func load() -> Data? { data }
    func save(_ data: Data) { self.data = data }
}
