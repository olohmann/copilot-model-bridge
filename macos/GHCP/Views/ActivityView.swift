import GHCPCore
import SwiftUI

struct ActivityView: View {
    enum Pane: String, CaseIterable, Identifiable {
        case requests, models, health
        var id: String { rawValue }
        var title: String { rawValue.capitalized }
        var symbol: String {
            switch self {
            case .requests: "list.bullet.rectangle"
            case .models: "chart.bar"
            case .health: "heart.text.square"
            }
        }
    }

    @State private var pane: Pane?

    init(initialPane: Pane = .requests) {
        _pane = State(initialValue: initialPane)
    }

    // A fixed sidebar keeps navigation in place; per-pane controls live in
    // the pane itself, so switching panes never reflows the toolbar.
    var body: some View {
        NavigationSplitView {
            List(Pane.allCases, selection: $pane) { p in
                Label(p.title, systemImage: p.symbol).tag(p)
            }
            .navigationSplitViewColumnWidth(min: 150, ideal: 170, max: 220)
        } detail: {
            switch pane ?? .requests {
            case .requests: RequestsTab()
            case .models: ModelsTab()
            case .health: HealthTab()
            }
        }
        .navigationTitle("Copilot Model Bridge Activity")
    }
}

// MARK: Requests

private struct RequestsTab: View {
    @Environment(AppModel.self) private var model
    @State private var selection: RequestRecord.ID?
    @State private var search = ""
    @State private var client = "All"
    @State private var filter: Filter = .all
    @State private var sortOrder = [KeyPathComparator(\RequestRecord.start, order: .reverse)]

    enum Filter: String, CaseIterable, Identifiable {
        case all = "All", failures = "Failures", tools = "Tool calls", inFlight = "In flight"
        var id: String { rawValue }
    }

    private var records: [RequestRecord] {
        model.activity.records.filter { r in
            (client == "All" || r.client == client)
                && matches(r)
                && (search.isEmpty || [r.displayModel, r.client, r.errorMessage ?? "", r.toolNames.joined(separator: " ")]
                    .contains { $0.localizedCaseInsensitiveContains(search) })
        }
        .sorted(using: sortOrder)
    }

    private func matches(_ r: RequestRecord) -> Bool {
        switch filter {
        case .all: true
        case .failures: r.outcomeValue.isFailure
        case .tools: !r.toolNames.isEmpty
        case .inFlight: r.outcomeValue == .inFlight
        }
    }

    private var clients: [String] {
        ["All"] + Set(model.activity.records.map(\.client)).sorted()
    }

    var body: some View {
        VStack(spacing: 0) {
            HStack(spacing: 12) {
                TextField("Search model, client, tool or error", text: $search)
                    .textFieldStyle(.roundedBorder)
                    .frame(maxWidth: 280)
                Picker("Client", selection: $client) { ForEach(clients, id: \.self, content: Text.init) }
                    .fixedSize()
                Picker("Show", selection: $filter) { ForEach(Filter.allCases) { Text($0.rawValue).tag($0) } }
                    .pickerStyle(.segmented)
                    .labelsHidden()
                    .fixedSize()
                Spacer()
                Text("\(records.count) of \(model.activity.records.count)")
                    .font(.caption.monospacedDigit()).foregroundStyle(.secondary)
            }
            .padding(.horizontal, 12)
            .padding(.vertical, 8)
            Divider()
            table
        }
    }

    private var table: some View {
        Table(records, selection: $selection, sortOrder: $sortOrder) {
            TableColumn("Time", value: \.start) { r in Text(r.start, format: .dateTime.hour().minute().second()) }
                .width(min: 70, ideal: 80)
            TableColumn("Outcome", value: \.outcome) { r in
                Label(r.outcomeTitle, systemImage: r.outcomeSymbol).foregroundStyle(r.outcomeColor)
            }
            .width(min: 90, ideal: 110)
            TableColumn("Client", value: \.client).width(min: 70, ideal: 90)
            TableColumn("Model", value: \.displayModel).width(min: 120, ideal: 170)
            TableColumn("API") { r in Text("\(r.api)\(r.stream ? " · stream" : "")") }.width(min: 70, ideal: 100)
            TableColumn("Duration", value: \.durationMs) { r in Text(r.durationText).monospacedDigit() }
                .width(min: 60, ideal: 70)
            TableColumn("TTFT") { r in Text(r.firstTokenMs.map { Format.duration(ms: $0) } ?? "—").monospacedDigit() }
                .width(min: 50, ideal: 60)
            TableColumn("Tools") { r in Text(r.toolNames.isEmpty ? "" : r.toolNames.joined(separator: ", ")).lineLimit(1) }
            TableColumn("Tokens") { r in
                Text(r.usage.map { "\(Format.tokens($0.inputTokens)) → \(Format.tokens($0.outputTokens))" } ?? "—").monospacedDigit()
            }
            .width(min: 70, ideal: 90)
        }
        .inspector(isPresented: .constant(selection != nil)) {
            if let r = model.activity.records.first(where: { $0.id == selection }) {
                RequestDetail(record: r)
                    .inspectorColumnWidth(min: 260, ideal: 320)
            }
        }
        .overlay {
            if records.isEmpty {
                ContentUnavailableView("No requests", systemImage: "tray",
                                       description: Text("Requests made to \(model.baseURL.absoluteString) appear here. Prompts and responses are never recorded."))
            }
        }
    }
}

private struct RequestDetail: View {
    @Environment(AppModel.self) private var model
    let record: RequestRecord

    var body: some View {
        Form {
            Section {
                LabeledContent("Outcome") { Label(record.outcomeTitle, systemImage: record.outcomeSymbol).foregroundStyle(record.outcomeColor) }
                LabeledContent("HTTP status", value: record.status.map(String.init) ?? "—")
                LabeledContent("Started", value: record.start.formatted(date: .abbreviated, time: .standard))
                LabeledContent("Duration", value: record.durationText)
                LabeledContent("First token", value: record.firstTokenMs.map { Format.duration(ms: $0) } ?? "—")
            }
            Section("Request") {
                LabeledContent("Client", value: record.client)
                LabeledContent("Model", value: record.displayModel)
                LabeledContent("Endpoint", value: "\(record.api.uppercased()) \(record.endpoint)")
                LabeledContent("Streaming", value: record.stream ? "Yes" : "No")
                if let e = record.reasoningEffort { LabeledContent("Reasoning", value: e) }
                if let a = record.attachments, a > 0 { LabeledContent("Attachments", value: "\(a)") }
                if record.toolResume == true { LabeledContent("Tool round", value: "Resumed parked session") }
            }
            if !record.toolNames.isEmpty {
                Section("Tool calls") { ForEach(Array(record.toolNames.enumerated()), id: \.offset) { Text($0.element).font(.callout.monospaced()) } }
            }
            if let u = record.usage {
                Section("Usage") {
                    LabeledContent("Input tokens", value: "\(u.inputTokens)")
                    LabeledContent("Output tokens", value: "\(u.outputTokens)")
                    if u.cacheReadTokens > 0 { LabeledContent("Cache read", value: "\(u.cacheReadTokens)") }
                    if u.reasoningTokens > 0 { LabeledContent("Reasoning tokens", value: "\(u.reasoningTokens)") }
                    if u.cost > 0 { LabeledContent("Cost", value: String(format: "%.3f", u.cost)) }
                }
            }
            if record.errorType != nil || record.errorMessage != nil {
                Section("Error") {
                    if let t = record.errorType { LabeledContent("Type", value: t) }
                    if let m = record.errorMessage {
                        Text(m).font(.callout.monospaced()).textSelection(.enabled)
                        Button("Copy Error") { model.copy(m) }
                    }
                }
            }
        }
        .formStyle(.grouped)
    }
}

// MARK: Models

private struct ModelsTab: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        VStack(alignment: .leading, spacing: 12) {
            if let s = model.stats {
                HStack(spacing: 24) {
                    StatTile(title: "Requests", value: "\(s.requests)")
                    StatTile(title: "Errors", value: "\(s.errors)")
                    StatTile(title: "In flight", value: "\(s.inFlight)")
                    StatTile(title: "Tokens in / out", value: "\(Format.tokens(s.usage.inputTokens)) / \(Format.tokens(s.usage.outputTokens))")
                    StatTile(title: "Since", value: s.since.formatted(date: .omitted, time: .shortened))
                }
                Table(s.models) {
                    TableColumn("Model", value: \.model).width(min: 120, ideal: 150)
                    TableColumn("Requests") { m in Text("\(m.requests)").monospacedDigit() }.width(min: 60, ideal: 80)
                    TableColumn("Errors") { m in Text("\(m.errors)").monospacedDigit().foregroundStyle(m.errors > 0 ? .red : .primary) }
                        .width(min: 50, ideal: 70)
                    TableColumn("Tool rounds") { m in Text("\(m.toolCalls)").monospacedDigit() }.width(min: 70, ideal: 90)
                    TableColumn("p50") { m in Text(Format.duration(ms: m.p50Ms)).monospacedDigit() }.width(min: 60, ideal: 80)
                    TableColumn("p95") { m in Text(Format.duration(ms: m.p95Ms)).monospacedDigit() }.width(min: 60, ideal: 80)
                    TableColumn("Tokens in / out") { m in Text("\(Format.tokens(m.usage.inputTokens)) / \(Format.tokens(m.usage.outputTokens))").monospacedDigit() }
                        .width(min: 100, ideal: 130)
                    TableColumn("Last used") { m in Text(m.lastUsed, style: .relative) }.width(min: 90, ideal: 130)
                }
                if !s.clients.isEmpty {
                    Text("Clients: " + s.clients.sorted { $0.value > $1.value }.map { "\($0.key) \($0.value)" }.joined(separator: " · "))
                        .font(.callout).foregroundStyle(.secondary)
                }
            } else {
                ContentUnavailableView("No statistics yet", systemImage: "chart.bar")
            }
        }
        .padding()
    }
}

private struct StatTile: View {
    let title: String
    let value: String

    var body: some View {
        VStack(alignment: .leading) {
            Text(title).font(.caption).foregroundStyle(.secondary)
            Text(value).font(.title3.monospacedDigit())
        }
    }
}

// MARK: Health

private struct HealthTab: View {
    @Environment(AppModel.self) private var model

    var body: some View {
        Form {
            Section("Server") {
                LabeledContent("State") { Label(model.health.title, systemImage: model.health.symbol).foregroundStyle(model.health.color) }
                if let d = model.health.detail { Text(d).foregroundStyle(.secondary) }
                if let s = model.status {
                    LabeledContent("Version", value: s.version)
                    LabeledContent("OpenAI API", value: "http://\(s.listenAddr)/v1")
                    LabeledContent("Ollama API", value: "http://\(s.listenAddr)")
                    LabeledContent("Uptime", value: Format.uptime(s.uptimeSeconds))
                    LabeledContent("Parked tool sessions", value: "\(s.parkedSessions)")
                    LabeledContent("Process ID", value: "\(s.pid)")
                }
                HStack {
                    Button("Open Server Log") { model.openLogs() }
                    Button("Restart Server") { model.restartServer() }
                }
            }
            if let h = model.status?.health {
                Section("GitHub Copilot") {
                    LabeledContent("Signed in", value: h.authenticated ? "Yes" : "No")
                    if let l = h.login { LabeledContent("Account", value: l) }
                    if let t = h.authType { LabeledContent("Auth type", value: t) }
                    if let host = h.host { LabeledContent("Host", value: host) }
                    if let v = h.cliVersion { LabeledContent("CLI version", value: v) }
                    LabeledContent("Models available", value: "\(h.modelCount)")
                    if let m = h.authMessage { Text(m).foregroundStyle(.secondary) }
                    ForEach([h.statusError, h.authError, h.quotaError].compactMap { $0 }, id: \.self) {
                        Text($0).foregroundStyle(.red).font(.callout)
                    }
                    if let c = h.checkedAt { LabeledContent("Checked", value: c.formatted(date: .omitted, time: .standard)) }
                    HStack {
                        if !h.authenticated { Button("Sign In…") { model.signIn() } }
                        Button("Refresh") { Task { await model.refreshHealth() } }
                    }
                }
                if let quota = h.quota, !quota.isEmpty {
                    Section("Quota") {
                        ForEach(quota.keys.sorted(), id: \.self) { name in
                            let q = quota[name]!
                            VStack(alignment: .leading) {
                                HStack {
                                    Text(name.replacingOccurrences(of: "_", with: " ").capitalized)
                                    Spacer()
                                    Text(q.unlimited ? "Unlimited" : "\(q.used) / \(q.entitlement)").monospacedDigit()
                                }
                                if !q.unlimited { ProgressView(value: max(0, min(100, 100 - q.remainingPercentage)), total: 100) }
                                if let r = q.resetDate { Text("Resets \(r.formatted(date: .abbreviated, time: .omitted))").font(.caption).foregroundStyle(.secondary) }
                            }
                        }
                    }
                }
            }
        }
        .formStyle(.grouped)
    }
}
