import Foundation

/// Sparkle update channels. Stable items carry no channel and reach everyone;
/// pre-releases are published on the beta channel, which users opt into.
public enum UpdateChannels {
    public static let beta = "beta"
    /// UserDefaults key of the "Include beta versions" setting.
    public static let includeBetasKey = "IncludeBetaUpdates"

    /// Whether betas are offered: the user's choice, or, until they make one,
    /// whether the running build is itself a pre-release, so testers keep
    /// receiving the next beta and stable users never see one.
    public static func includesBetas(appVersion: String, userChoice: Bool?) -> Bool {
        userChoice ?? appVersion.contains("-")
    }

    public static func allowed(includeBetas: Bool) -> Set<String> {
        includeBetas ? [beta] : []
    }
}
