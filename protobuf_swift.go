// Swift client decoders for explicitly negotiated protobuf responses.

package apisdkgen

//nolint:dupword // Generated Swift identifiers are not prose.
const swiftProtobufReader = `
private struct ProtobufReader {
    private let data: Data
    private var offset: Int

    init(_ data: Data) {
        self.data = data
        offset = data.startIndex
    }

    var isAtEnd: Bool { offset == data.endIndex }

    func invalid(_ reason: String) -> DecodingError {
        .dataCorrupted(.init(codingPath: [], debugDescription: "Invalid protobuf at byte \(offset - data.startIndex): \(reason)"))
    }

    private mutating func advance(_ count: Int) throws -> Range<Int> {
        guard count <= data.endIndex - offset else { throw invalid("Truncated field") }
        let start = offset
        offset += count
        return start..<offset
    }

    private mutating func varint() throws -> UInt64 {
        var value: UInt64 = 0
        for shift in stride(from: 0, through: 63, by: 7) {
            guard !isAtEnd else { throw invalid("Truncated varint") }
            let byte = data[offset]
            offset += 1
            guard shift != 63 || byte <= 1 else { throw invalid("Varint overflow") }
            value |= UInt64(byte & 0x7f) << shift
            if byte < 0x80 { return value }
        }
        throw invalid("Varint overflow")
    }

    mutating func tag() throws -> (UInt64, UInt64) {
        let value = try varint()
        let field = value >> 3
        let wire = value & 7
        guard field > 0 && field <= 0x1fff_ffff && wire <= 5 else { throw invalid("Invalid field tag") }
        return (field, wire)
    }

    mutating func integer(signed: Bool = false) throws -> Int {
        let bits = try varint()
        guard let value = signed ? Int(exactly: Int64(bitPattern: bits)) : Int(exactly: bits) else { throw invalid("Integer exceeds Swift Int range") }
        return value
    }

    mutating func double() throws -> Double {
        let range = try advance(8)
        var bits: UInt64 = 0
        for (i, index) in range.enumerated() {
            bits |= UInt64(data[index]) << (i * 8)
        }
        return Double(bitPattern: bits)
    }

    mutating func bytes() throws -> Data {
        let length = try varint()
        guard let count = Int(exactly: length) else { throw invalid("Field length overflow") }
        let range = try advance(count)
        return data[range]
    }

    mutating func string() throws -> String {
        let value = try bytes()
        guard let text = String(data: value, encoding: .utf8) else { throw invalid("Invalid UTF-8") }
        // Foundation may remove a leading BOM. It is part of the protobuf string value.
        if value.starts(with: [0xef, 0xbb, 0xbf]) { return String(decoding: value, as: UTF8.self) }
        return text
    }

    mutating func optionalString() throws -> String? {
        let value = try string()
        return value.isEmpty ? nil : value
    }

    mutating func skip(field: UInt64, wire: UInt64) throws {
        if wire != 3 {
            try skipValue(wire: wire)
            return
        }
        // Match legacy groups iteratively to avoid recursion on unknown fields.
        var groups = [field]
        while let group = groups.last {
            let (field, wire) = try tag()
            switch wire {
            case 3:
                groups.append(field)
            case 4:
                guard field == group else { throw invalid("Mismatched end group") }
                groups.removeLast()
            default:
                try skipValue(wire: wire)
            }
        }
    }

    private mutating func skipValue(wire: UInt64) throws {
        switch wire {
        case 0: _ = try varint()
        case 1: _ = try advance(8)
        case 2: _ = try bytes()
        case 5: _ = try advance(4)
        default: throw invalid("Unexpected end group")
        }
    }
}
`

const swiftProtobufTimeParts = `
private struct ProtobufTimeParts {
    var seconds: Int64 = 0
    var nanos: Int32 = 0

    func milliseconds(timestamp: Bool) throws -> Int64 {
        let valid = timestamp
            ? (-62135596800...253402300799).contains(seconds) && (0..<1000000000).contains(nanos)
            : (-315576000000...315576000000).contains(seconds) && (-999999999...999999999).contains(nanos)
                && !(seconds < 0 && nanos > 0) && !(seconds > 0 && nanos < 0)
        guard valid else { throw invalid() }
        let borrow = timestamp && seconds < 0 && nanos != 0
        let signedNanos = borrow ? nanos - 1000000000 : nanos
        let fraction = (signedNanos + (signedNanos < 0 ? -500000 : 500000)) / 1000000
        let ms = seconds * 1000 + (borrow ? 1000 : 0) + Int64(fraction)
        guard timestamp ? ms < 253402300800000 : (-315576000000999...315576000000999).contains(ms) else {
            throw invalid()
        }
        return ms
    }

    private func invalid() -> DecodingError {
        .dataCorrupted(.init(codingPath: [], debugDescription: "Protobuf time out of range"))
    }
}

private extension ProtobufReader {
    mutating func mergeTime(into parts: inout ProtobufTimeParts) throws {
        var reader = ProtobufReader(try bytes())
        while !reader.isAtEnd {
            let (field, wire) = try reader.tag()
            switch field {
            case 1:
                guard wire == 0 else { throw reader.invalid("Wrong wire type") }
                parts.seconds = Int64(bitPattern: try reader.varint())
            case 2:
                guard wire == 0 else { throw reader.invalid("Wrong wire type") }
                parts.nanos = Int32(truncatingIfNeeded: try reader.varint())
            default:
                try reader.skip(field: field, wire: wire)
            }
        }
    }
}
`
