import Foundation
import XCTest
@testable import DrillCore

final class DrillTests: XCTestCase {
    let id = "20261217T121314123456Z"
    let digest = String(repeating: "a", count: 64)
    let root = URL(fileURLWithPath: "/Users/test/演練 archive; absolute")

    func testReceipt() {
        let text = id + " " + digest
        XCTAssertEqual(Receipt(text + "\n")?.text, text)
        for bad in ["", text + " more", String(text.dropLast()), text.uppercased(),
                    "../" + text, "20261217T12131412345０Z " + digest, id + " " + digest + "0"] {
            XCTAssertNil(Receipt(bad))
        }
    }

    func testExplicitLocalSelection() {
        var drill = Drill()
        for url in [nil, URL(string: "https://example.invalid/"), URL(string: "file://host/archive"),
                    URL(fileURLWithPath: "/"), URL(string: "file:///tmp/../etc")] {
            drill.select(url)
            XCTAssertNil(drill.begin())
        }
        drill.select(root)
        XCTAssertNil(drill.begin(verify: "bad"))
        XCTAssertEqual(drill.begin()?.arguments, ["backup", root.path])
        XCTAssertNil(drill.begin())
        drill.select(nil)
        XCTAssertEqual(drill.root, root)
        drill.finish(.failed)
        XCTAssertEqual(drill.outcome, .failed)
        let request = drill.begin(verify: id + " " + digest)
        XCTAssertEqual(request?.arguments, ["verify", root.path, id, digest])
        drill.finish(.failed)
        drill.select(nil)
        XCTAssertEqual(drill.outcome, .ready)
        XCTAssertNil(drill.root)
    }

    func testEditedReceiptInvalidatesVerification() throws {
        let pin = try XCTUnwrap(Receipt(id + " " + digest))
        var drill = Drill()
        drill.select(root)
        XCTAssertNotNil(drill.begin(verify: pin.text))
        drill.invalidateResult()
        XCTAssertTrue(drill.busy)
        drill.finish(.verified(pin))
        drill.invalidateResult()
        XCTAssertEqual(drill.outcome, .ready)
        XCTAssertEqual(drill.root, root)
    }

    func testProcessContract() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: false)
        defer { try? FileManager.default.removeItem(at: dir) }
        let tool = dir.appendingPathComponent("fixture")
        let receipt = try XCTUnwrap(Receipt(id + " " + digest))
        var drill = Drill()
        drill.select(root)
        let backup = try XCTUnwrap(drill.begin())
        drill.finish(.created(receipt))
        let verify = try XCTUnwrap(drill.begin(verify: receipt.text))
        XCTAssertEqual(backup.execute(tool), .failed)
        func fixture(_ script: String) throws {
            try Data(("#!/bin/sh\n" + script + "\n").utf8).write(to: tool)
            try FileManager.default.setAttributes([.posixPermissions: 0o700], ofItemAtPath: tool.path)
        }
        try fixture("""
        [ "$2" = '\(root.path)' ] || exit 1
        case "$1" in
          backup) [ "$#" = 2 ] || exit 1; echo '\(receipt.text)' ;;
          verify) [ "$#" = 4 ] && [ "$3 $4" = '\(receipt.text)' ] || exit 1 ;;
          *) exit 1 ;;
        esac
        """)
        XCTAssertEqual(backup.execute(tool), .created(receipt))
        XCTAssertEqual(verify.execute(tool), .verified(receipt))
        try fixture("echo '\(receipt.text)'\nexit 1")
        XCTAssertEqual(backup.execute(tool), .incomplete(receipt))
        XCTAssertEqual(verify.execute(tool), .failed)
        try fixture("echo malformed")
        XCTAssertEqual(backup.execute(tool), .failed)
        XCTAssertEqual(verify.execute(tool), .failed)
        try fixture("echo denied >&2\nexit 1")
        XCTAssertEqual(backup.execute(tool), .failed)
        XCTAssertEqual(verify.execute(tool), .failed)
    }
}
