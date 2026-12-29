// Linux URLSession byte adapter for generated HTTP client tests.
import Foundation
@_exported import FoundationNetworking

// data(for:) has already completed. Cancelling a bare FoundationNetworking
// task would try to access a request that was never installed.
private final class CompletedTask: URLSessionDataTask, @unchecked Sendable {
    override func cancel() {}
}

extension URLSession {
    struct AsyncBytes: AsyncSequence {
        typealias Element = UInt8
        let data: Data
        let task: URLSessionDataTask
        struct Iterator: AsyncIteratorProtocol {
            var iterator: Data.Iterator
            mutating func next() async -> UInt8? { iterator.next() }
        }
        func makeAsyncIterator() -> Iterator {
            Iterator(iterator: data.makeIterator())
        }
    }
    func bytes(for request: URLRequest) async throws -> (AsyncBytes, URLResponse) {
        let (data, response) = try await data(for: request)
        return (AsyncBytes(data: data, task: CompletedTask()), response)
    }
}
