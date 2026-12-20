import GHCPCore
import SwiftUI

/// Browses the account's Copilot models: capabilities, limits, what is new
/// and what was retired.
struct ModelsView: View {
    @Environment(AppModel.self) private var model
    @State private var search = ""
    @State private var showAll = false
    @State private var selection: String?
    @State private var sortOrder = [KeyPathComparator(\Row.rank), KeyPathComparator(\Row.vendor), KeyPathComparator(\Row.name)]

    struct Row: Identifiable {
        let model: CopilotModel
        let isNew: Bool
        var id: String { model.id }
        var name: String { model.name }
        var vendor: String { model.vendor }
        var rank: Int { ["available": 0, "hidden": 1, "disabled": 2][model.status] ?? 3 }
        var context: Int { model.contextWindow ?? 0 }
        var output: Int { model.maxOutputTokens ?? 0 }
        var levels: String { model.reasoningEfforts.joined(separator: ", ") }
    }

    var body: some View {
        VStack(spacing: 0) {
            if let error = model.models?.error {
                Label("The model catalog is unavailable: \(error)", systemImage: "exclamationmark.triangle.fill")
                    .foregroundStyle(.orange)
                    .frame(maxWidth: .infinity, alignment: .leading)
                    .padding(10)
                Divider()
            }
            if model.models == nil {
                ContentUnavailableView(model.connected ? "Loading models…" : "Waiting for the server…",
                                       systemImage: "square.stack.3d.up")
            } else {
                table
                footer
            }
        }
        .searchable(text: $search, placement: .toolbar, prompt: "Name, ID, vendor or capability")
        .toolbar {
            ToolbarItem {
                Button("Refresh", systemImage: "arrow.clockwise") { Task { await model.loadModels(refresh: true) } }
                    .disabled(model.refreshingModels || !model.connected)
                    .help("Fetch the model catalog from Copilot now")
            }
        }
        .task { await model.loadModels(refresh: false) }
    }

    private var rows: [Row] {
        let q = search.trimmingCharacters(in: .whitespaces).lowercased()
        return (model.models?.models ?? [])
            .filter { showAll || $0.isAvailable }
            .filter { m in
                q.isEmpty || ([m.name, m.id, m.vendor, m.status, m.api ?? ""] + capabilities(m).map(\.name))
                    .contains { $0.lowercased().contains(q) }
            }
            .map { Row(model: $0, isNew: model.modelTracker.isNew($0.id)) }
            .sorted(using: sortOrder)
    }

    private var table: some View {
        Table(rows, selection: $selection, sortOrder: $sortOrder) {
            TableColumn("Model", value: \.name) { row in
                VStack(alignment: .leading, spacing: 1) {
                    HStack(spacing: 6) {
                        Text(row.name).fontWeight(.medium)
                        if row.isNew {
                            Text("New").font(.caption2.bold()).foregroundStyle(.white)
                                .padding(.horizontal, 5).padding(.vertical, 1)
                                .background(.green, in: Capsule())
                        }
                        if row.model.preview { Text("Preview").font(.caption2).foregroundStyle(.secondary) }
                    }
                    Text(row.id).font(.caption.monospaced()).foregroundStyle(.secondary)
                }
            }
            .width(min: 200, ideal: 240)
            TableColumn("Vendor", value: \.vendor).width(min: 70, ideal: 90)
            TableColumn("Status", value: \.rank) { row in
                Text(row.model.status.capitalized)
                    .foregroundStyle(row.model.isAvailable ? .primary : .secondary)
                    .help(statusHelp(row.model.status))
            }
            .width(min: 60, ideal: 75)
            TableColumn("Context", value: \.context) { row in
                Text(row.model.contextWindow.map(tokens) ?? "—").monospacedDigit()
            }
            .width(min: 55, ideal: 65)
            TableColumn("Output", value: \.output) { row in
                Text(row.model.maxOutputTokens.map(tokens) ?? "—").monospacedDigit()
            }
            .width(min: 50, ideal: 60)
            TableColumn("Capabilities") { row in
                HStack(spacing: 6) {
                    ForEach(capabilities(row.model), id: \.name) { c in
                        Image(systemName: c.symbol).help(c.name).accessibilityLabel(c.name)
                    }
                }
                .foregroundStyle(.secondary)
            }
            .width(min: 110, ideal: 130)
            TableColumn("Reasoning", value: \.levels).width(min: 90, ideal: 150)
            TableColumn("API") { row in Text(row.model.api == "responses" ? "Responses" : "Chat") }
                .width(min: 60, ideal: 75)
        }
        .contextMenu(forSelectionType: String.self) { ids in
            if let id = ids.first {
                Button("Copy Model ID") { model.copy(id) }
            }
        }
    }

    @ViewBuilder
    private var footer: some View {
        let removed = model.modelTracker.recentlyRemoved()
        let all = model.models?.models ?? []
        HStack(alignment: .firstTextBaseline, spacing: 12) {
            Toggle("Show hidden and disabled (\(all.count - all.filter(\.isAvailable).count))", isOn: $showAll)
                .help("Hidden models are served but not in the Copilot model picker; disabled ones must be enabled in your Copilot settings")
            Text("\(all.filter(\.isAvailable).count) available")
            if !removed.isEmpty {
                Text("Recently removed: " + removed.map { "\($0.name) (\($0.removedAt.formatted(date: .abbreviated, time: .omitted)))" }
                    .joined(separator: ", "))
                    .lineLimit(2)
            }
            Spacer()
            Button("Open in Browser") { NSWorkspace.shared.open(model.modelsPageURL) }
                .buttonStyle(.link)
                .disabled(!model.connected)
                .help("Open the server's models page, \(model.modelsPageURL.absoluteString)")
        }
        .font(.caption)
        .foregroundStyle(.secondary)
        .padding(.horizontal, 12)
        .padding(.vertical, 8)
    }

    private func capabilities(_ m: CopilotModel) -> [(name: String, symbol: String)] {
        var out: [(String, String)] = []
        if m.tools { out.append(("tools", "wrench.and.screwdriver")) }
        if m.vision { out.append(("vision", "eye")) }
        if !m.reasoningEfforts.isEmpty { out.append(("reasoning", "brain")) }
        if m.structuredOutputs { out.append(("json schema", "curlybraces")) }
        if m.files { out.append(("files", "doc")) }
        return out
    }

    private func statusHelp(_ status: String) -> String {
        switch status {
        case "available": "In the Copilot model picker"
        case "hidden": "Served, but not in the Copilot model picker (for example a pinned version)"
        case "disabled": "Enable it in your Copilot settings on github.com first"
        default: status
        }
    }

    private func tokens(_ n: Int) -> String {
        n >= 1_000_000 ? (Double(n) / 1_000_000).formatted(.number.precision(.fractionLength(0...2))) + "M"
            : n >= 1000 ? "\((n + 500) / 1000)k" : "\(n)"
    }
}
