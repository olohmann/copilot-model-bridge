import Foundation
import Observation
import Security
import ServiceManagement

/// User preferences, persisted in UserDefaults (the client API key lives in
/// the Keychain).
@MainActor @Observable
final class AppSettings {
    private let defaults: UserDefaults

    var port: Int {
        didSet {
            if !(1...65535).contains(port) { port = oldValue }
            defaults.set(port, forKey: "port")
        }
    }
    var defaultModel: String { didSet { defaults.set(defaultModel, forKey: "defaultModel") } }
    var logLevel: String { didSet { defaults.set(logLevel, forKey: "logLevel") } }
    var notificationsEnabled: Bool { didSet { defaults.set(notificationsEnabled, forKey: "notificationsEnabled") } }
    /// Off by default: the app never touches Raycast's configuration unless
    /// the user opts in.
    var raycastEnabled: Bool { didSet { defaults.set(raycastEnabled, forKey: "raycastEnabled") } }
    /// Off by default, like Raycast: Claude Code's and Codex's configuration
    /// files are never read or written unless the user opts in.
    var claudeCodeEnabled: Bool { didSet { defaults.set(claudeCodeEnabled, forKey: "claudeCodeEnabled") } }
    var codexEnabled: Bool { didSet { defaults.set(codexEnabled, forKey: "codexEnabled") } }
    /// The model of the Codex profile; empty picks one from the catalog.
    var codexModel: String { didSet { defaults.set(codexModel, forKey: "codexModel") } }
    var apiKey: String {
        didSet { Keychain.set(apiKey.isEmpty ? nil : apiKey, account: "client-api-key") }
    }

    var launchAtLogin: Bool {
        get { SMAppService.mainApp.status == .enabled }
        set {
            do {
                if newValue { try SMAppService.mainApp.register() } else { try SMAppService.mainApp.unregister() }
            } catch {
                launchAtLoginError = error.localizedDescription
            }
            launchAtLoginRevision += 1
        }
    }
    var launchAtLoginError: String?
    /// Bumped to re-read SMAppService state in views.
    private(set) var launchAtLoginRevision = 0

    init() {
        defaults = UserDefaults.standard
        defaults.register(defaults: [
            "port": 8080, "defaultModel": "", "logLevel": "info",
            "notificationsEnabled": false, "raycastEnabled": false,
            "claudeCodeEnabled": false, "codexEnabled": false, "codexModel": "",
        ])
        let storedPort = defaults.integer(forKey: "port")
        port = (1...65535).contains(storedPort) ? storedPort : 8080
        defaultModel = defaults.string(forKey: "defaultModel") ?? ""
        logLevel = defaults.string(forKey: "logLevel") ?? "info"
        notificationsEnabled = defaults.bool(forKey: "notificationsEnabled")
        raycastEnabled = defaults.bool(forKey: "raycastEnabled")
        claudeCodeEnabled = defaults.bool(forKey: "claudeCodeEnabled")
        codexEnabled = defaults.bool(forKey: "codexEnabled")
        codexModel = defaults.string(forKey: "codexModel") ?? ""
        apiKey = Keychain.get(account: "client-api-key") ?? ""
    }

    /// Fixed settings for screenshot mode: nothing is read from the user's
    /// defaults or Keychain (property observers don't run in init).
    init(sample: Void) {
        defaults = UserDefaults(suiteName: "io.lohmann.copilot-model-bridge.screenshots") ?? .standard
        port = 8080
        defaultModel = ""
        logLevel = "info"
        notificationsEnabled = true
        raycastEnabled = true
        claudeCodeEnabled = true
        codexEnabled = true
        codexModel = ""
        apiKey = ""
    }

    /// The settings that require a server restart to take effect.
    var launchSignature: LaunchSignature {
        LaunchSignature(port: port, defaultModel: defaultModel, logLevel: logLevel, apiKey: apiKey)
    }
}

struct LaunchSignature: Equatable, Sendable {
    var port: Int
    var defaultModel: String
    var logLevel: String
    var apiKey: String
}

enum Keychain {
    private static let service = "io.lohmann.copilot-model-bridge"

    static func get(account: String) -> String? {
        let query: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
            kSecReturnData as String: true,
            kSecMatchLimit as String: kSecMatchLimitOne,
        ]
        var item: CFTypeRef?
        guard SecItemCopyMatching(query as CFDictionary, &item) == errSecSuccess, let data = item as? Data else { return nil }
        return String(data: data, encoding: .utf8)
    }

    static func set(_ value: String?, account: String) {
        let base: [String: Any] = [
            kSecClass as String: kSecClassGenericPassword,
            kSecAttrService as String: service,
            kSecAttrAccount as String: account,
        ]
        SecItemDelete(base as CFDictionary)
        guard let value else { return }
        var add = base
        add[kSecValueData as String] = Data(value.utf8)
        add[kSecAttrAccessible as String] = kSecAttrAccessibleAfterFirstUnlockThisDeviceOnly
        SecItemAdd(add as CFDictionary, nil)
    }
}
