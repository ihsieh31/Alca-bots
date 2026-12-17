import Foundation
import HostPolicy

guard CommandLine.arguments.count == 2, let policy = HostPolicy(CommandLine.arguments[1]) else {
    FileHandle.standardError.write(Data("Expected one HTTPS DNS origin, without a path or credentials.\n".utf8))
    exit(1)
}
print(policy.display, terminator: "")
