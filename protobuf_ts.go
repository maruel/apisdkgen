// Dependency-free TypeScript decoders for opted-in protobuf responses.

package apisdkgen

import (
	"encoding/json/jsontext"
	"fmt"
	"reflect"
	"strings"
)

type tsProtobufWriter struct {
	b *strings.Builder
}

func (w *tsProtobufWriter) write(messages []protobufMessage, roots map[reflect.Type]struct{}) error {
	b := w.b
	b.WriteString(tsProtobufReader)
	hasTime := protobufHasField(messages, protobufTimeTypes...)
	if hasTime {
		b.WriteString(tsProtobufTimeInt32)
	}
	b.WriteString("  };\n\n")
	if hasTime {
		b.WriteString(tsProtobufTimeParts)
	}
	for i := range messages {
		if err := w.writeMessage(&messages[i]); err != nil {
			return err
		}
	}
	b.WriteString("  return {\n")
	for i := range messages {
		if _, ok := roots[messages[i].Type]; !ok {
			continue
		}
		fmt.Fprintf(b, "    decode%[1]s: (data: globalThis.Uint8Array) => decode%[1]s(new Reader(data)),\n", typeName(messages[i].Type))
	}
	b.WriteString("  };\n})();\n\n")
	return nil
}

func (w *tsProtobufWriter) writeMessage(m *protobufMessage) error {
	b := w.b
	n := typeName(m.Type)
	fmt.Fprintf(b, "  function decode%s(reader: globalThis.InstanceType<typeof Reader>): %s {\n", n, n)
	for i := range m.Fields {
		if f := &m.Fields[i]; f.isTime() {
			fmt.Fprintf(b, "    let time%d: ProtobufTimeParts | undefined;\n", f.Number)
		}
	}
	b.WriteString("    const value: " + n + " = {\n")
	for i := range m.Fields {
		f := &m.Fields[i]
		if f.OmitZero {
			continue
		}
		k, err := jsontext.AppendQuote(nil, f.Name)
		if err != nil {
			return err
		}
		var zero string
		switch {
		case f.Repeated:
			zero = "[]"
		case f.Type == apidtoTimeType:
			zero = "new globalThis.Date(0)"
		case f.stringZero != nil:
			if f.Type.Kind() == reflect.Pointer {
				zero = "null"
				break
			}
			q, err := jsontext.AppendQuote(nil, *f.stringZero)
			if err != nil {
				return err
			}
			zero = string(q)
		case f.Type.Kind() == reflect.String:
			zero = "\"\""
		default:
			zero = "0"
		}
		fmt.Fprintf(b, "      [%s]: %s,\n", k, zero)
	}
	b.WriteString(`    };
    while (!reader.done) {
      const tag = reader.tag();
      const wire = tag & 7;
      switch (tag >>> 3) {
`)
	for i := range m.Fields {
		if err := w.writeField(&m.Fields[i]); err != nil {
			return err
		}
	}
	b.WriteString(`        default:
          reader.skip(tag);
      }
    }
`)
	for i := range m.Fields {
		f := &m.Fields[i]
		if !f.isTime() {
			continue
		}
		k, err := jsontext.AppendQuote(nil, f.Name)
		if err != nil {
			return err
		}
		ms := fmt.Sprintf("timeMilliseconds(time%d, %t)", f.Number, f.Type == apidtoTimeType)
		v := ms + " / 1000"
		if f.Type == apidtoTimeType {
			v = "new globalThis.Date(" + ms + ")"
		}
		fmt.Fprintf(b, "    if (time%d) value[%s] = %s;\n", f.Number, k, v)
	}
	b.WriteString("    return value;\n  }\n\n")
	return nil
}

func (w *tsProtobufWriter) writeField(f *protobufField) error {
	b := w.b
	k, err := jsontext.AppendQuote(nil, f.Name)
	if err != nil {
		return err
	}
	member := "value[" + string(k) + "]"
	switch {
	case f.stringZero != nil:
		q, err := jsontext.AppendQuote(nil, *f.stringZero)
		if err != nil {
			return err
		}
		read := "reader.string(wire) || " + string(q)
		var assign string
		switch {
		case f.Repeated:
			assign = member + ".push(" + read + ")"
		case f.OmitZero && f.Name == "__proto__":
			assign = fmt.Sprintf("globalThis.Object.defineProperty(value, %s, { value: %s, writable: true, enumerable: true, configurable: true })", k, read)
		default:
			assign = member + " = " + read
		}
		fmt.Fprintf(b, "        case %d:\n          %s;\n          break;\n", f.Number, assign)
	case f.Repeated:
		fmt.Fprintf(b, "        case %d:\n          %s.push(reader.message(wire, decode%s));\n          break;\n", f.Number, member, typeName(f.Type.Elem()))
	case f.isTime():
		fmt.Fprintf(b, "        case %[1]d:\n          time%[1]d = reader.message(wire, child => mergeTime(child, time%[1]d));\n          break;\n", f.Number)
	case f.OmitZero:
		fmt.Fprintf(b, "        case %d: {\n          const text = reader.string(wire);\n", f.Number)
		fmt.Fprintf(b, "          if (text === \"\") delete %s;\n", member)
		if f.Name == "__proto__" {
			fmt.Fprintf(b, "          else globalThis.Object.defineProperty(value, %s, { value: text, writable: true, enumerable: true, configurable: true });\n", k)
		} else {
			fmt.Fprintf(b, "          else %s = text;\n", member)
		}
		b.WriteString("          break;\n        }\n")
	default:
		var read string
		switch f.Type {
		case reflect.TypeFor[float64]():
			read = "reader.double(wire)"
		case reflect.TypeFor[int64]():
			read = "reader.integer(wire, true)"
		case reflect.TypeFor[uint64]():
			read = "reader.integer(wire, false)"
		default:
			read = "reader.string(wire)"
		}
		fmt.Fprintf(b, "        case %d:\n          %s = %s;\n          break;\n", f.Number, member, read)
	}
	return nil
}

const tsProtobufReader = `const protobufResponses = (() => {
  const textDecoder = new globalThis.TextDecoder("utf-8", { fatal: true, ignoreBOM: true });
  const Reader = class {
    private readonly view: globalThis.DataView;
    private offset = 0;
    private end: number;

    constructor(private readonly data: globalThis.Uint8Array) {
      this.end = data.length;
      this.view = new globalThis.DataView(data.buffer, data.byteOffset, data.byteLength);
    }

    get done(): boolean {
      return this.offset === this.end;
    }

    private invalid(): never {
      throw new globalThis.Error("Malformed protobuf response");
    }

    private take(size: number): number {
      const start = this.offset;
      if (size > this.end - start) this.invalid();
      this.offset += size;
      return start;
    }

    private varintBits(): number | bigint {
      let byte = this.view.getUint8(this.take(1));
      if (byte < 128) return byte;
      // Seven groups fit exactly in a number. Keep wider bits exact until
      // the caller applies the field's signedness and width.
      let value = byte & 127;
      for (let scale = 128; scale < 2 ** 49; scale *= 128) {
        byte = this.view.getUint8(this.take(1));
        value += (byte & 127) * scale;
        if (byte < 128) return value;
      }
      let wide = globalThis.BigInt(value);
      for (let shift = 49; ; shift += 7) {
        byte = this.view.getUint8(this.take(1));
        if (shift === 63 && byte > 1) this.invalid();
        wide |= globalThis.BigInt(byte & 127) << globalThis.BigInt(shift);
        if (byte < 128) return wide;
      }
    }

    private varint(signed: boolean): number {
      const bits = this.varintBits();
      return typeof bits === "number" ? bits : globalThis.Number(signed ? globalThis.BigInt.asIntN(64, bits) : bits);
    }

    tag(): number {
      const tag = this.varint(false);
      if (tag < 8 || tag > 0xffffffff) this.invalid();
      return tag;
    }

    integer(wire: number, signed: boolean): number {
      if (wire !== 0) this.invalid();
      return this.varint(signed);
    }

    double(wire: number): number {
      if (wire !== 1) this.invalid();
      return this.view.getFloat64(this.take(8), true);
    }

    message<T>(wire: number, decode: (reader: this) => T): T {
      if (wire !== 2) this.invalid();
      const size = this.varint(false);
      if (size > this.end - this.offset) this.invalid();
      const outer = this.end;
      this.end = this.offset + size;
      const value = decode(this);
      this.end = outer;
      return value;
    }

    string(wire: number): string {
      if (wire !== 2) this.invalid();
      const size = this.varint(false);
      const start = this.take(size);
      // Avoid allocating a subarray and crossing into TextDecoder for short ASCII IDs.
      if (size <= 16) {
        let text = "";
        let i = start;
        for (; i + 4 <= this.offset; i += 4) {
          const word = this.view.getUint32(i);
          if (word & 0x80808080) return this.utf8(start);
          text += globalThis.String.fromCharCode(word >>> 24, (word >>> 16) & 255, (word >>> 8) & 255, word & 255);
        }
        for (; i < this.offset; i++) {
          const byte = this.view.getUint8(i);
          if (byte >= 128) return this.utf8(start);
          text += globalThis.String.fromCharCode(byte);
        }
        return text;
      }
      return this.utf8(start);
    }

    private utf8(start: number): string {
      try {
        return textDecoder.decode(this.data.subarray(start, this.offset));
      } catch {
        return this.invalid();
      }
    }

    skip(tag: number): void {
      // Unknown groups may nest, so track their end tags without recursion.
      const groups: number[] = [];
      for (;;) {
        const field = tag >>> 3;
        switch (tag & 7) {
          case 0: this.varint(false); break;
          case 1: this.take(8); break;
          case 2: this.take(this.varint(false)); break;
          case 3: groups.push(field); break;
          case 4: if (groups.pop() !== field) this.invalid(); break;
          case 5: this.take(4); break;
          default: this.invalid();
        }
        if (groups.length === 0) return;
        tag = this.tag();
      }
    }
`

const tsProtobufTimeInt32 = `
    int32(wire: number): number {
      if (wire !== 0) this.invalid();
      const bits = this.varintBits();
      return typeof bits === "number" ? bits | 0 : globalThis.Number(globalThis.BigInt.asIntN(32, bits));
    }
`

const tsProtobufTimeParts = `  type ProtobufTimeParts = { seconds: number; nanos: number };

  function mergeTime(reader: globalThis.InstanceType<typeof Reader>, prior: ProtobufTimeParts | undefined): ProtobufTimeParts {
    const parts = prior ?? { seconds: 0, nanos: 0 };
    while (!reader.done) {
      const tag = reader.tag();
      const wire = tag & 7;
      switch (tag >>> 3) {
        case 1: parts.seconds = reader.integer(wire, true); break;
        case 2: parts.nanos = reader.int32(wire); break;
        default: reader.skip(tag);
      }
    }
    return parts;
  }

  function timeMilliseconds({ seconds, nanos }: ProtobufTimeParts, timestamp: boolean): number {
    // Validate after all fragments have contributed their final values.
    if (timestamp
      ? seconds < -62135596800 || seconds > 253402300799 || nanos < 0 || nanos >= 1e9
      : globalThis.Math.abs(seconds) > 315576000000 || globalThis.Math.abs(nanos) >= 1e9 ||
        (seconds < 0 && nanos > 0) || (seconds > 0 && nanos < 0)) {
      throw new globalThis.Error("Malformed protobuf response");
    }
    if (timestamp && seconds < 0 && nanos !== 0) {
      seconds++;
      nanos -= 1e9;
    }
    // Round just the signed fraction to keep the entire range exact in milliseconds.
    const fraction = globalThis.Math.floor((globalThis.Math.abs(nanos) + 500000) / 1000000);
    const ms = seconds * 1000 + (nanos < 0 ? -fraction : fraction);
    if (timestamp ? ms >= 253402300800000 : globalThis.Math.abs(ms) >= 315576000001000) {
      throw new globalThis.Error("Malformed protobuf response");
    }
    return ms;
  }

`
