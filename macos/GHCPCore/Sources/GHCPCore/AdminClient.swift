import Foundation

public enum AdminClientError: Error, LocalizedError, Equatable {
    case http(Int, String)
    case invalidResponse

    public var errorDescription: String? {
        switch self {
        case let .http(code, message): "HTTP \(code): \(message)"
        case .invalidResponse: "Invalid response from server"
        }
    }
}

/// Client for the server's loopback admin API (`/admin/v1/*`).
public struct AdminClient: Sendable {
    public let baseURL: URL
    private let token: String
    private let session: URLSession

    public init(baseURL: URL, token: String, session: URLSession = .shared) {
        self.baseURL = baseURL
        self.token = token
        self.session = session
    }

    public func status() async throws -> ServerStatus {
        try await get("admin/v1/status")
    }

    public func refreshHealth() async throws -> ServerStatus {
        try await send(request(path: "admin/v1/health/refresh", method: "POST"))
    }

    public func requests(limit: Int = 500) async throws -> [RequestRecord] {
        let list: RequestList = try await get("admin/v1/requests?limit=\(limit)")
        return list.requests
    }

    public func stats() async throws -> ActivityStats {
        try await get("admin/v1/stats")
    }

    /// Every catalog model, including hidden and disabled ones, and the
    /// changes the server saw since it started.
    public func models() async throws -> ModelCatalogSnapshot {
        try await get("admin/v1/models")
    }

    /// Like `models()`, but has the server fetch the catalog from Copilot first.
    public func refreshModels() async throws -> ModelCatalogSnapshot {
        try await send(request(path: "admin/v1/models/refresh", method: "POST", timeout: 30))
    }

    /// Streams activity events until the connection ends or the task is
    /// cancelled. Callers reconnect on error.
    public func events() -> AsyncThrowingStream<ActivityEvent, Error> {
        let req = request(path: "admin/v1/events", method: "GET", timeout: .infinity)
        let session = session
        return AsyncThrowingStream { continuation in
            let task = Task {
                do {
                    let (bytes, response) = try await session.bytes(for: req)
                    try Self.check(response, body: nil)
                    var parser = SSELineParser()
                    let decoder = AdminJSON.decoder()
                    // `bytes.lines` drops the blank lines that end SSE events;
                    // the server sends one data line per event, so terminate
                    // each event after its line.
                    for try await line in bytes.lines {
                        _ = parser.feed(line)
                        guard let data = parser.feed("") else { continue }
                        if let event = try? decoder.decode(ActivityEvent.self, from: Data(data.utf8)) {
                            continuation.yield(event)
                        }
                    }
                    continuation.finish()
                } catch {
                    continuation.finish(throwing: error)
                }
            }
            continuation.onTermination = { _ in task.cancel() }
        }
    }

    private func get<T: Decodable>(_ path: String) async throws -> T {
        try await send(request(path: path, method: "GET"))
    }

    private func send<T: Decodable>(_ req: URLRequest) async throws -> T {
        let (data, response) = try await session.data(for: req)
        try Self.check(response, body: data)
        return try AdminJSON.decoder().decode(T.self, from: data)
    }

    private func request(path: String, method: String, timeout: TimeInterval = 10) -> URLRequest {
        var req = URLRequest(url: URL(string: path, relativeTo: baseURL)!)
        req.httpMethod = method
        req.timeoutInterval = timeout
        req.setValue("Bearer \(token)", forHTTPHeaderField: "Authorization")
        return req
    }

    static func check(_ response: URLResponse, body: Data?) throws {
        guard let http = response as? HTTPURLResponse else { throw AdminClientError.invalidResponse }
        guard (200..<300).contains(http.statusCode) else {
            let message = body.flatMap { String(data: $0, encoding: .utf8) } ?? ""
            throw AdminClientError.http(http.statusCode, message)
        }
    }
}

/// Fetches the OpenAI-compatible model catalog from the local proxy.
public enum ModelCatalog {
    public static func fetch(baseURL: URL, apiKey: String?, session: URLSession = .shared) async throws -> [CatalogModel] {
        var req = URLRequest(url: baseURL.appending(path: "models"))
        req.timeoutInterval = 30
        if let apiKey, !apiKey.isEmpty {
            req.setValue("Bearer \(apiKey)", forHTTPHeaderField: "Authorization")
        }
        let (data, response) = try await session.data(for: req)
        try AdminClient.check(response, body: data)
        return try AdminJSON.decoder().decode(ModelList.self, from: data).data
    }
}
