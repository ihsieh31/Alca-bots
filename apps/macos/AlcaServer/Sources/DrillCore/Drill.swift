import Foundation

public struct Receipt: Equatable, Sendable {
    public let id: String
    public let digest: String
    public var text: String { "\(id) \(digest)" }

    public init?(_ text: String) {
        let parts = text.split(whereSeparator: { $0.isWhitespace })
        guard parts.count == 2 else { return nil }
        let id = String(parts[0]), digest = String(parts[1])
        guard id.utf8.count == 22, digest.utf8.count == 64,
              id.range(of: "^[0-9]{8}T[0-9]{12}Z$", options: .regularExpression) != nil,
              digest.utf8.allSatisfy({ (48...57).contains($0) || (97...102).contains($0) })
        else { return nil }
        self.id = id
        self.digest = digest
    }
}

public enum Outcome: Equatable, Sendable {
    case ready, running, created(Receipt), verified(Receipt), failed
    // The helper may publish a receipt but fail to prune an older backup.
    case incomplete(Receipt)
}

public struct Request: Equatable, Sendable {
    fileprivate let root: URL
    fileprivate let pin: Receipt?
    var arguments: [String] {
        if let pin { return ["verify", root.path, pin.id, pin.digest] }
        return ["backup", root.path]
    }

    public func runBundled() -> Outcome {
        execute(Bundle.main.bundleURL.appendingPathComponent("Contents/Helpers/alca-maintenance"))
    }

    // Only the test target can substitute an executable. Never invoke a shell.
    func execute(_ helper: URL) -> Outcome {
        let task = Process(), output = Pipe()
        task.executableURL = helper
        task.arguments = arguments
        task.environment = ["PATH": "/usr/bin:/bin"]
        task.standardInput = FileHandle.nullDevice
        task.standardError = FileHandle.nullDevice
        task.standardOutput = output
        do {
            try task.run()
            let data = output.fileHandleForReading.readDataToEndOfFile()
            task.waitUntilExit()
            guard task.terminationReason == .exit else { return .failed }
            if let pin {
                return task.terminationStatus == 0 && data.isEmpty ? .verified(pin) : .failed
            }
            guard data.count <= 128, let text = String(data: data, encoding: .utf8),
                  let receipt = Receipt(text) else { return .failed }
            return task.terminationStatus == 0 ? .created(receipt) : .incomplete(receipt)
        } catch {
            return .failed
        }
    }
}

public struct Drill: Sendable {
    public private(set) var root: URL?
    public private(set) var outcome: Outcome = .ready
    public var busy: Bool { outcome == .running }
    public init() {}

    public mutating func select(_ url: URL?) {
        guard !busy else { return }
        root = nil
        outcome = .ready
        guard let url, url.isFileURL, (url.host ?? "").isEmpty, url.path.hasPrefix("/"),
              url.path != "/", url.standardizedFileURL.path == url.path,
              url.query == nil, url.fragment == nil else { return }
        root = url
    }

    public mutating func begin(verify text: String? = nil) -> Request? {
        guard let root, !busy else { return nil }
        let pin = text.flatMap(Receipt.init)
        guard text == nil || pin != nil else { return nil }
        outcome = .running
        return Request(root: root, pin: pin)
    }

    public mutating func invalidateResult() {
        if !busy { outcome = .ready }
    }

    public mutating func finish(_ result: Outcome) {
        guard busy else { return }
        outcome = result
    }
}
