import Foundation

/// Decides whether the app runs from an installed `.app` bundle. Sparkle only
/// starts there, so Xcode debug runs and intermediate build products stay quiet.
public enum AppBundleCheck {
    public static func isProperBundle(path: String, bundleID: String?) -> Bool {
        guard let bundleID, !bundleID.isEmpty else { return false }
        let url = URL(fileURLWithPath: path).standardizedFileURL
        guard url.pathExtension == "app" else { return false }
        let components = url.pathComponents
        if components.contains("DerivedData") { return false }
        // xcodebuild -derivedDataPath build/dd (scripts/build-app.sh)
        for (i, c) in components.enumerated().dropLast() where c == "build" && components[i + 1] == "dd" {
            return false
        }
        return true
    }
}
