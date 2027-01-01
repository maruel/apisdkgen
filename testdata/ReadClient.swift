// Checks negotiated and legacy responses through the generated Swift SDK.
import Foundation

@main private struct ReadClient {
    static func main() async throws {
        let url = CommandLine.arguments[1]
        let client = ApiClient(baseURL: url, preferProtobuf: true)
        let responses = try await [
            ApiClient(baseURL: url).readStats(mode: "default"),
            client.ordinary(), client.readStats(mode: "legacy"), client.readStats(mode: "binary"), client.readStats(mode: "large"),
        ]
        for value in responses {
            precondition(value.warning == "retained" && value.items.count == 2)
            let sample = value.items[0]
            precondition(sample.delta == Int.min && value.items[1].delta == 0)
            precondition(sample.id == "雪" && sample.count == 4503599627370499 && sample.rate == 23.5)
            precondition(abs(sample.at.timeIntervalSince1970 + 1.234) < 0.000001)
            precondition(sample.took == 1.501)
            let zero = value.items[1]
            let maximum = "18446744073709551615"
            precondition(sample.owner == maximum && sample.parent == "0" && sample.alternate == maximum)
            precondition(sample.related == ["0", maximum])
            precondition(zero.escaped == "$id\"\\\u{1}")
            precondition(zero.owner == "0" && zero.parent == nil && zero.alternate == nil && zero.related.isEmpty)
            precondition(zero.id.isEmpty && zero.count == 0 && zero.at.timeIntervalSince1970 == 0 && zero.took == 0)
        }
        let official = try await client.readStats(mode: "official")
        let rounded = try await client.readStats(mode: "official-json")
        precondition(official.items.count == rounded.items.count)
        for (bin, json) in zip(official.items, rounded.items) {
            precondition(bin.at == json.at && bin.took == json.took)
            precondition(bin.owner == json.owner && bin.parent == json.parent && bin.related == json.related)
        }
        for mode in CommandLine.arguments.dropFirst(2) {
            do {
                _ = try await client.readStats(mode: mode)
                fatalError("accepted \(mode)")
            } catch DecodingError.dataCorrupted(let context) {
                if mode.hasPrefix("header-") {
                    precondition(context.debugDescription == "Invalid Protobuf-Message header, expected readsdk.v1.testReadings", mode)
                }
            }
        }
        let empty = try await client.readStats(mode: "empty")
        precondition(empty.items.isEmpty && empty.warning == nil)
        do {
            _ = try await client.readStats(mode: "truncated")
            fatalError("accepted truncated message")
        } catch is DecodingError {}
        do {
            _ = try await client.readStats(mode: "error")
            fatalError("accepted error")
        } catch let error as ApiError {
            precondition(error.statusCode == 400 && error.message == "invalid")
        }
    }
}
