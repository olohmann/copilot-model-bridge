import Foundation
import GHCPCore
import Observation
import Sparkle

/// Owns Sparkle's updater. It only starts from an installed app bundle, so
/// debug runs and screenshot rendering never check for updates.
@MainActor @Observable
final class UpdaterService: NSObject {
    @ObservationIgnored private var controller: SPUStandardUpdaterController?
    @ObservationIgnored private var observations: [NSKeyValueObservation] = []

    private(set) var canCheckForUpdates = false
    private(set) var lastUpdateCheckDate: Date?

    private(set) var isAvailable = false

    static var shouldStart: Bool {
        AppBundleCheck.isProperBundle(path: Bundle.main.bundlePath, bundleID: Bundle.main.bundleIdentifier)
            && !ProcessInfo.processInfo.arguments.contains("--render-screenshots")
    }

    /// Starts Sparkle once, from the app delegate; later calls are no-ops.
    func start(enabled: Bool = UpdaterService.shouldStart) {
        guard enabled, controller == nil else { return }
        let controller = SPUStandardUpdaterController(
            startingUpdater: false, updaterDelegate: self, userDriverDelegate: self)
        self.controller = controller
        controller.startUpdater()
        isAvailable = true
        let updater = controller.updater
        syncFromUpdater()
        observations = [
            updater.observe(\.canCheckForUpdates, options: [.new]) { [weak self] _, _ in
                Task { @MainActor in self?.syncFromUpdater() }
            },
            updater.observe(\.lastUpdateCheckDate, options: [.new]) { [weak self] _, _ in
                Task { @MainActor in self?.syncFromUpdater() }
            },
        ]
    }

    var automaticallyChecksForUpdates: Bool {
        get {
            access(keyPath: \.automaticallyChecksForUpdates)
            return controller?.updater.automaticallyChecksForUpdates ?? false
        }
        set {
            withMutation(keyPath: \.automaticallyChecksForUpdates) {
                controller?.updater.automaticallyChecksForUpdates = newValue
            }
        }
    }

    /// "Include beta versions": defaults to on in beta builds, off in stable ones.
    var includesBetaUpdates: Bool {
        get {
            access(keyPath: \.includesBetaUpdates)
            return Self.includesBetas()
        }
        set {
            withMutation(keyPath: \.includesBetaUpdates) {
                UserDefaults.standard.set(newValue, forKey: UpdateChannels.includeBetasKey)
            }
        }
    }

    nonisolated static func includesBetas() -> Bool {
        let version = Bundle.main.object(forInfoDictionaryKey: "CFBundleShortVersionString") as? String ?? ""
        let choice = UserDefaults.standard.object(forKey: UpdateChannels.includeBetasKey) as? Bool
        return UpdateChannels.includesBetas(appVersion: version, userChoice: choice)
    }

    func checkForUpdates() {
        controller?.checkForUpdates(nil)
    }

    private func syncFromUpdater() {
        guard let updater = controller?.updater else { return }
        canCheckForUpdates = updater.canCheckForUpdates
        lastUpdateCheckDate = updater.lastUpdateCheckDate
    }
}

extension UpdaterService: SPUUpdaterDelegate {
    /// Beta items in the feed are offered only to users who include betas.
    nonisolated func allowedChannels(for updater: SPUUpdater) -> Set<String> {
        UpdateChannels.allowed(includeBetas: UpdaterService.includesBetas())
    }
}

extension UpdaterService: SPUStandardUserDriverDelegate {
    /// A menu bar app has no Dock icon to badge; show gentle reminders instead of stealing focus.
    nonisolated var supportsGentleScheduledUpdateReminders: Bool { true }
}
