// Kotlin protobuf response decoders for explicitly selected SDK message graphs.

package apisdkgen

//nolint:dupword // Consecutive Kotlin statements read and advance offset.
const kotlinProtobufReader = `    private class ProtobufResponseReader(
        private val data: ByteArray,
        private var offset: Int = 0,
        private val end: Int = data.size,
    ) {
        val hasNext: Boolean get() = offset < end

        private fun malformed(): Nothing = throw java.io.IOException("Malformed protobuf response")

        private fun advance(size: Int): Int {
            if (size < 0 || size > end - offset) malformed()
            val start = offset
            offset += size
            return start
        }

        private fun readByte(): Int = data[advance(1)].toInt() and 255

        private fun readVarint(): Long {
            var bits = 0L
            for (shift in 0..63 step 7) {
                val byte = readByte()
                if (shift == 63 && byte > 1) malformed()
                bits = bits or ((byte and 127).toLong() shl shift)
                if (byte < 128) return bits
            }
            malformed()
        }

        private fun readLength(): Int {
            val length = readVarint()
            if (length < 0L || length > (end - offset).toLong()) malformed()
            return length.toInt()
        }

        fun readTag(): Int {
            val tag = readVarint()
            if (tag !in 8L..0xffffffffL) malformed()
            return tag.toInt()
        }

        fun readInt64(wire: Int): Long {
            if (wire != 0) malformed()
            return readVarint()
        }

        fun readCounter(wire: Int): Long {
            val bits = readInt64(wire)
            // Match the Kotlin JSON DTO's Long range for uint64 counters.
            if (bits < 0) throw java.io.IOException("Protobuf uint64 exceeds Long.MAX_VALUE")
            return bits
        }

        fun readDouble(wire: Int): Double {
            if (wire != 1) malformed()
            val start = advance(8)
            var bits = 0L
            for (i in 0..7) {
                bits = bits or ((data[start + i].toLong() and 255L) shl (8 * i))
            }
            return Double.fromBits(bits)
        }

        fun readString(wire: Int): String {
            if (wire != 2) malformed()
            val start = advance(readLength())
            return data.decodeToString(start, offset, throwOnInvalidSequence = true)
        }

        fun readMessage(wire: Int): ProtobufResponseReader {
            if (wire != 2) malformed()
            val start = advance(readLength())
            return ProtobufResponseReader(data, start, offset)
        }

        private fun skipValue(wire: Int) {
            when (wire) {
                0 -> readVarint()
                1 -> advance(8)
                2 -> advance(readLength())
                5 -> advance(4)
                else -> malformed()
            }
        }

        fun skip(tag: Int) {
            val wire = tag and 7
            if (wire != 3) {
                skipValue(wire)
                return
            }
            // Unknown groups may nest. Track matching delimiters without recursion.
            val groups = ArrayDeque<Int>()
            groups.addLast(tag ushr 3)
            while (groups.isNotEmpty()) {
                val inner = readTag()
                when (inner and 7) {
                    3 -> groups.addLast(inner ushr 3)
                    4 -> if (groups.removeLast() != (inner ushr 3)) malformed()
                    else -> skipValue(inner and 7)
                }
            }
        }
    }

`

const kotlinProtobufTimeParts = `    private class ProtobufTimeParts {
        private var seconds = 0L
        private var nanos = 0

        fun merge(reader: ProtobufResponseReader) {
            while (reader.hasNext) {
                val tag = reader.readTag()
                val wire = tag and 7
                when (tag ushr 3) {
                    1 -> seconds = reader.readInt64(wire)
                    2 -> nanos = reader.readInt64(wire).toInt()
                    else -> reader.skip(tag)
                }
            }
        }

        fun milliseconds(timestamp: Boolean): Long {
            val valid = if (timestamp) {
                seconds in -62135596800L..253402300799L && nanos in 0..<1000000000
            } else {
                seconds in -315576000000L..315576000000L && nanos in -999999999..999999999 &&
                    !(seconds < 0 && nanos > 0) && !(seconds > 0 && nanos < 0)
            }
            if (!valid) throw java.io.IOException("Malformed protobuf response")
            val borrow = timestamp && seconds < 0 && nanos != 0
            val signedNanos = if (borrow) nanos - 1000000000 else nanos
            val fraction = (signedNanos + if (signedNanos < 0) -500000 else 500000) / 1000000
            val ms = seconds * 1000 + (if (borrow) 1000 else 0) + fraction
            if (if (timestamp) ms >= 253402300800000L else ms !in -315576000000999L..315576000000999L) {
                throw java.io.IOException("Malformed protobuf response")
            }
            return ms
        }
    }

`
