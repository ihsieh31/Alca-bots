import Foundation

public enum Destination: Equatable, Sendable {
    case main, subframe, newWindow
}

public enum Decision: Equatable, Sendable {
    case allow, block, confirmExternal(String)
}

private struct Origin: Equatable, Sendable {
    let scheme: String
    let host: String
    let port: Int

    var text: String {
        let standard = scheme == "https" ? 443 : 80
        return scheme + "://" + host + (port == standard ? "" : ":\(port)")
    }

    // Use only unambiguous ASCII DNS authorities. Never accept escaped hosts,
    // userinfo, noncanonical ports, numeric host aliases or trailing dots.
    init?(_ raw: String) {
        guard let separator = raw.range(of: "://"),
              !raw.utf8.contains(where: { $0 <= 32 || $0 == 127 || $0 == 92 }) else { return nil }
        let scheme = raw[..<separator.lowerBound].lowercased()
        guard scheme == "https" || scheme == "http" else { return nil }
        let authority = raw[separator.upperBound...].prefix { !"/?#".contains($0) }
        let parts = authority.split(separator: ":", omittingEmptySubsequences: false)
        guard parts.count == 1 || parts.count == 2, let name = parts.first,
              !name.isEmpty, name.utf8.count <= 253, name.utf8.allSatisfy({ $0 < 128 }) else { return nil }
        let host = name.lowercased()
        let labels = host.split(separator: ".", omittingEmptySubsequences: false)
        guard labels.count > 1, let last = labels.last, last.first?.isLetter == true,
              labels.allSatisfy({ label in
                  (1...63).contains(label.count) && label.first != "-" && label.last != "-" &&
                  label.allSatisfy { $0.isLetter || $0.isNumber || $0 == "-" }
              }) else { return nil }
        var port = scheme == "https" ? 443 : 80
        if parts.count == 2 {
            guard let value = Int(parts[1]), (1...65535).contains(value),
                  String(value) == parts[1] else { return nil }
            port = value
        }
        guard let parsed = URL(string: raw), parsed.user == nil, parsed.password == nil,
              parsed.scheme?.lowercased() == scheme, parsed.host?.lowercased() == host,
              parsed.port == (parts.count == 2 ? port : nil) else { return nil }
        self.scheme = scheme
        self.host = host
        self.port = port
    }
}

public struct HostPolicy: Sendable {
    private let origin: Origin
    public let home: URL
    public var display: String { origin.text }

    public init?(_ configuration: String) {
        guard let pin = Origin(configuration), pin.scheme == "https",
              let parts = URLComponents(string: configuration),
              parts.percentEncodedPath.isEmpty || parts.percentEncodedPath == "/",
              parts.query == nil, parts.fragment == nil,
              let url = URL(string: pin.text + "/") else { return nil }
        origin = pin
        home = url
    }

    public func permitsResponse(_ url: URL?, mainFrame: Bool) -> Bool {
        guard mainFrame, let url else { return false }
        return Origin(url.absoluteString) == origin
    }

    public func decide(_ url: URL?, destination: Destination, source: URL?,
                       sourceIsMain: Bool, clicked: Bool, method: String?) -> Decision {
        guard destination != .subframe, let url, let target = Origin(url.absoluteString) else { return .block }
        if target == origin {
            return destination == .main ? .allow : .block
        }
        guard clicked, method == "GET", permitsResponse(source, mainFrame: sourceIsMain) else {
            return .block
        }
        return .confirmExternal(target.text)
    }
}
