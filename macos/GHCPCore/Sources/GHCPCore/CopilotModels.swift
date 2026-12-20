import Foundation

/// A model in the Copilot catalog, from the admin API's GET /admin/v1/models.
public struct CopilotModel: Codable, Sendable, Equatable, Identifiable {
    public var id: String
    public var name: String
    public var vendor: String
    public var version: String?
    public var preview: Bool
    /// "available" (in the Copilot model picker), "hidden" (served but not in
    /// the picker) or "disabled" (must be enabled in the Copilot settings).
    public var status: String
    /// The upstream API the server uses: "chat_completions" or "responses".
    public var api: String?
    public var endpoints: [String]
    public var contextWindow: Int?
    public var maxPromptTokens: Int?
    public var maxOutputTokens: Int?
    public var vision: Bool
    public var tools: Bool
    public var parallelToolCalls: Bool
    public var structuredOutputs: Bool
    public var files: Bool
    public var reasoningEfforts: [String]
    public var firstSeen: Date

    public init(id: String, name: String, vendor: String = "", status: String = "available", version: String? = nil,
                preview: Bool = false, api: String? = nil, endpoints: [String] = [], contextWindow: Int? = nil,
                maxPromptTokens: Int? = nil, maxOutputTokens: Int? = nil, vision: Bool = false, tools: Bool = false,
                parallelToolCalls: Bool = false, structuredOutputs: Bool = false, files: Bool = false,
                reasoningEfforts: [String] = [], firstSeen: Date = Date()) {
        self.id = id
        self.name = name
        self.vendor = vendor
        self.version = version
        self.preview = preview
        self.status = status
        self.api = api
        self.endpoints = endpoints
        self.contextWindow = contextWindow
        self.maxPromptTokens = maxPromptTokens
        self.maxOutputTokens = maxOutputTokens
        self.vision = vision
        self.tools = tools
        self.parallelToolCalls = parallelToolCalls
        self.structuredOutputs = structuredOutputs
        self.files = files
        self.reasoningEfforts = reasoningEfforts
        self.firstSeen = firstSeen
    }

    public var isAvailable: Bool { status == "available" }
}

extension CopilotModel {
    /// Lists and flags the server leaves out or sends as null (older servers
    /// did for models Copilot lists without endpoints) decode as empty or
    /// false, so one odd catalog entry can't make the whole catalog unreadable.
    public init(from decoder: Decoder) throws {
        let c = try decoder.container(keyedBy: CodingKeys.self)
        func list(_ key: CodingKeys) throws -> [String] { try c.decodeIfPresent([String].self, forKey: key) ?? [] }
        func flag(_ key: CodingKeys) throws -> Bool { try c.decodeIfPresent(Bool.self, forKey: key) ?? false }
        let id = try c.decode(String.self, forKey: .id)
        self.init(
            id: id,
            name: try c.decodeIfPresent(String.self, forKey: .name) ?? id,
            vendor: try c.decodeIfPresent(String.self, forKey: .vendor) ?? "",
            status: try c.decodeIfPresent(String.self, forKey: .status) ?? "available",
            version: try c.decodeIfPresent(String.self, forKey: .version),
            preview: try flag(.preview),
            api: try c.decodeIfPresent(String.self, forKey: .api),
            endpoints: try list(.endpoints),
            contextWindow: try c.decodeIfPresent(Int.self, forKey: .contextWindow),
            maxPromptTokens: try c.decodeIfPresent(Int.self, forKey: .maxPromptTokens),
            maxOutputTokens: try c.decodeIfPresent(Int.self, forKey: .maxOutputTokens),
            vision: try flag(.vision),
            tools: try flag(.tools),
            parallelToolCalls: try flag(.parallelToolCalls),
            structuredOutputs: try flag(.structuredOutputs),
            files: try flag(.files),
            reasoningEfforts: try list(.reasoningEfforts),
            firstSeen: try c.decodeIfPresent(Date.self, forKey: .firstSeen) ?? Date())
    }
}

/// A catalog change the server saw since it started.
public struct CatalogChange: Codable, Sendable, Equatable {
    public var time: Date
    public var model: String
    public var name: String?
    /// "added", "removed" or "status".
    public var change: String
    public var status: String?
}

/// The GET /admin/v1/models response.
public struct ModelCatalogSnapshot: Codable, Sendable, Equatable {
    public var models: [CopilotModel]
    public var changes: [CatalogChange]
    /// Set when the server could not load the catalog.
    public var error: String?

    public init(models: [CopilotModel], changes: [CatalogChange] = [], error: String? = nil) {
        self.models = models
        self.changes = changes
        self.error = error
    }
}

/// Where a `ModelChangeTracker` keeps its state.
public protocol ModelTrackerStore {
    func load() -> Data?
    func save(_ data: Data)
}

/// Keeps tracker state in UserDefaults.
public struct UserDefaultsTrackerStore: ModelTrackerStore {
    let defaults: UserDefaults
    let key: String

    public init(defaults: UserDefaults = .standard, key: String = "modelTracker") {
        self.defaults = defaults
        self.key = key
    }

    public func load() -> Data? { defaults.data(forKey: key) }
    public func save(_ data: Data) { defaults.set(data, forKey: key) }
}

/// Remembers which models the app has seen, across app and server restarts
/// (the server's own change list starts over when it restarts). The first
/// catalog is the baseline: none of its models count as new.
public struct ModelChangeTracker {
    /// How long a newly added model is marked new.
    public static let newPeriod: TimeInterval = 7 * 24 * 3600
    /// How long a removed model is listed as recently removed.
    public static let removedPeriod: TimeInterval = 30 * 24 * 3600

    public struct Removed: Codable, Sendable, Equatable, Identifiable {
        public var id: String
        public var name: String
        public var status: String
        public var removedAt: Date
    }

    /// What changed in one catalog update.
    public struct Diff: Equatable {
        public var added: [CopilotModel] = []
        public var removed: [Removed] = []

        public var isEmpty: Bool { added.isEmpty && removed.isEmpty }

        /// A notification for the changes worth telling the user about:
        /// models that are or were in the model picker, and new models that
        /// need enabling. Hidden models (pinned versions, utility models) are
        /// left out.
        public var notification: (title: String, body: String)? {
            let added = added.filter { $0.status != "hidden" }
            let removed = removed.filter { $0.status != "hidden" }
            var lines: [String] = []
            if !added.isEmpty {
                lines.append("New: " + added.map { $0.status == "disabled" ? "\($0.name) (enable it in your Copilot settings)" : $0.name }
                    .joined(separator: ", "))
            }
            if !removed.isEmpty {
                lines.append("Removed: " + removed.map(\.name).joined(separator: ", "))
            }
            guard !lines.isEmpty else { return nil }
            let title = switch (added.count, removed.count) {
            case (1, 0): "New Copilot model: \(added[0].name)"
            case (_, 0): "\(added.count) new Copilot models"
            case (0, 1): "Copilot model removed: \(removed[0].name)"
            case (0, _): "\(removed.count) Copilot models removed"
            default: "Copilot models changed"
            }
            return (title, lines.joined(separator: "\n"))
        }
    }

    struct Known: Codable, Equatable {
        var name: String
        var status: String
        var firstSeen: Date
        var baseline: Bool
    }

    struct State: Codable, Equatable {
        var known: [String: Known] = [:]
        var removed: [Removed] = []
    }

    private(set) var state: State
    private let store: ModelTrackerStore

    public init(store: ModelTrackerStore) {
        self.store = store
        state = store.load().flatMap { try? JSONDecoder().decode(State.self, from: $0) } ?? State()
    }

    /// Records a complete catalog and returns what changed since the last
    /// one. Pass only catalogs that loaded successfully: an empty catalog
    /// would count every model as removed.
    public mutating func update(_ models: [CopilotModel], now: Date = Date()) -> Diff {
        let baseline = state.known.isEmpty
        var diff = Diff()
        let ids = Set(models.map(\.id))
        for m in models {
            if var k = state.known[m.id] {
                k.name = m.name
                k.status = m.status
                state.known[m.id] = k
            } else {
                state.known[m.id] = Known(name: m.name, status: m.status, firstSeen: now, baseline: baseline)
                state.removed.removeAll { $0.id == m.id }
                if !baseline { diff.added.append(m) }
            }
        }
        for (id, k) in state.known where !ids.contains(id) {
            state.known[id] = nil
            let r = Removed(id: id, name: k.name, status: k.status, removedAt: now)
            state.removed.append(r)
            diff.removed.append(r)
        }
        state.removed.removeAll { now.timeIntervalSince($0.removedAt) > Self.removedPeriod }
        diff.added.sort { $0.name < $1.name }
        diff.removed.sort { $0.name < $1.name }
        if let data = try? JSONEncoder().encode(state) { store.save(data) }
        return diff
    }

    /// Whether the model appeared after the baseline, within `newPeriod`.
    public func isNew(_ id: String, now: Date = Date()) -> Bool {
        guard let k = state.known[id], !k.baseline else { return false }
        return now.timeIntervalSince(k.firstSeen) < Self.newPeriod
    }

    /// When the app first saw the model; nil for baseline models.
    public func firstSeen(_ id: String) -> Date? {
        guard let k = state.known[id], !k.baseline else { return nil }
        return k.firstSeen
    }

    /// Models removed within `removedPeriod`, newest first.
    public func recentlyRemoved(now: Date = Date()) -> [Removed] {
        state.removed
            .filter { now.timeIntervalSince($0.removedAt) <= Self.removedPeriod }
            .sorted { $0.removedAt > $1.removedAt }
    }
}
