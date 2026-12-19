// Exercises typed URL queries independently of JSON bodies and SSE responses.
import Foundation
@_exported import FoundationNetworking

// Query fixtures are bounded single-event responses; lifecycle tests use SSETransport.swift.
extension URLSession {
    struct AsyncBytes: AsyncSequence {
        typealias Element = UInt8
        let data: Data
        let task: URLSessionDataTask
        struct Iterator: AsyncIteratorProtocol {
            var iterator: Data.Iterator
            mutating func next() async throws -> UInt8? { iterator.next() }
        }
        func makeAsyncIterator() -> Iterator { Iterator(iterator: data.makeIterator()) }
    }
    func bytes(for request: URLRequest) async throws -> (AsyncBytes, URLResponse) {
        try await withCheckedThrowingContinuation { continuation in
            var task: URLSessionDataTask?
            task = dataTask(with: request) { data, response, error in
                if let error { continuation.resume(throwing: error); return }
                guard let data, let response, let task else { continuation.resume(throwing: URLError(.badServerResponse)); return }
                continuation.resume(returning: (AsyncBytes(data: data, task: task), response))
            }
            task?.resume()
        }
    }
}

@main private struct QueryClient {
    static func main() async throws {
        let client = ApiClient(baseURL: CommandLine.arguments[1], tokenProvider: { "fixture" })
        let query = testQueryInputQuery(limit: 0, unread: false, text: "a +&雪", ids: "a,b", maybe: nil, extra: "ignored")
        let first = try await client.list(queryPath: "full", query: query)
        precondition(first.kind == "listed")
        let blank = try await client.list(queryPath: "blank", query: testQueryInputQuery(limit: 0, unread: false, text: "", ids: "a,b", maybe: nil, extra: "ignored"))
        precondition(blank.kind == "listed")
        let empty = try await client.list(queryPath: "empty", query: testQueryInputQuery(limit: nil, unread: nil, text: nil, ids: nil, maybe: nil, extra: "ignored"))
        precondition(empty.kind == "listed")
        let updated = try await client.update(query: query, req: testSDKEvent(kind: "request", text: nil), headers: ["X-Test": "expected"])
        precondition(updated.kind == "listed")
        let emptyPost = try await client.emptyPost()
        precondition(emptyPost.kind == "listed")
        let overridden = try await client.overrideHeaders(req: testSDKEvent(kind: "request", text: nil), headers: [
            "accept": "application/vnd.fixture.response+json",
            "content-type": "application/vnd.fixture.request+json",
            "x-request-id": "caller id",
            "idempotency-key": "\"caller key\"",
            "authorization": "Bearer ignored",
        ])
        precondition(overridden.kind == "listed")
        let reused = try await client.reuse(query: query, req: testQueryInput(limit: nil, unread: nil, text: nil, ids: nil, extra: "body"))
        precondition(reused.kind == "listed")
        let nilArray = try await client.rootArray()
        precondition(nilArray.isEmpty)
        let queryOnlyEmpty = try await client.queryOnlyEmpty(query: testStructOnlyQueryQuery())
        let queryOnlyValue = try await client.queryOnlyValue(query: testStructOnlyQueryQuery(since: "x"))
        precondition(queryOnlyEmpty.kind == "listed" && queryOnlyValue.kind == "listed")
        let headerBytes = try await client.rootBytesHeaders(headers: ["X-Test": "expected"])
        precondition(headerBytes == Data([0,1,255]))
        let bytes = try await client.rootBytes(req: Data([0,1,255]))
        let nestedBytes = try await client.rootNestedBytes(req: [Data([0,1,255]), Data()])
        precondition(bytes == Data([0,1,255]) && nestedBytes.count == 2 && nestedBytes[0] == Data([0,1,255]) && nestedBytes[1].isEmpty)
        let mappedBytes = try await client.rootBytesMap(req: ["x": Data([0,1,255]), "empty": Data()])
        precondition(mappedBytes.count == 2 && mappedBytes["x"] == Data([0,1,255]) && mappedBytes["empty"]?.isEmpty == true)
        let emptyList = try await client.rootList(req: [])
        let emptyMap = try await client.rootMap(req: [:])
        precondition(emptyList.isEmpty && emptyMap.isEmpty)
        do {
            _ = try await client.rateLimited()
            preconditionFailure("rate limit was not rejected")
        } catch let error as ApiError {
            precondition(error.statusCode == 429 && error.code == .other("UNKNOWN") && error.message == "rate limit exceeded\n" && error.retryAfter == "7" && error.requestId.map { $0.count == 22 && $0.allSatisfy { $0.isASCII && ($0.isLetter || $0.isNumber || $0 == "-" || $0 == "_") } } == true)
        }
        do {
            _ = try await client.failed(headers: ["x-request-id": "caller id"])
            preconditionFailure("error response was not rejected")
        } catch let error as ApiError {
            precondition(error.statusCode == 400 && error.code == .BadRequest && error.message == "bad item" && error.details?["id"] == .string("x") && error.retryAfter == nil && error.requestId?.isEmpty == false && error.requestId != "caller id")
        }
        let body = ErrorResponse(error: ErrorDetails(code: .BadRequest, message: "", request_id: "r"), details: nil)
        precondition(body.error.request_id == "r")
        for stream in [client.events(query: query), client.eventsReconnecting(query: query), client.namedEvents(query: query), client.namedEventsReconnecting(query: query)] {
            var iterator = stream.makeAsyncIterator()
            let event = try await iterator.next()
            precondition(event?.kind == "listed")
        }
    }
}
