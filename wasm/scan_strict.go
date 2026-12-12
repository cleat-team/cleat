package wasm

import (
	"encoding/binary"
	"fmt"
)

// readLEB128U32Strict reads a LEB128-encoded unsigned 32-bit integer and
// rejects any encoding that does not fit a u32. Returns (value, bytesRead), or
// (0, 0) when the input is truncated, runs past five bytes, or sets bits above
// bit 31 in the fifth byte. It is separate from readLEB128U32 on purpose: that
// one is the tolerant build-path decoder and is left unchanged (see
// StrictImportList's doc comment).
func readLEB128U32Strict(data []byte) (uint32, int) {
	var result uint32
	var shift uint
	bytesRead := 0
	for {
		if bytesRead >= len(data) || bytesRead >= 5 {
			return 0, 0
		}
		b := data[bytesRead]
		// The fifth byte supplies bits 28..31. Only its low four bits may be
		// set, so anything above 0x0f -- including a continuation bit -- is
		// either out of range or longer than five bytes.
		if bytesRead == 4 && b > 0x0f {
			return 0, 0
		}
		bytesRead++
		result |= uint32(b&0x7f) << shift
		if b&0x80 == 0 {
			return result, bytesRead
		}
		shift += 7
	}
}

// readNameStrict reads a WASM name (length-prefixed UTF-8 string) with the
// strict length decoder, so an over-long LEB cannot silently truncate to a
// shorter name. Returns ("", 0) on error.
func readNameStrict(data []byte) (string, int) {
	length, n := readLEB128U32Strict(data)
	if n == 0 {
		return "", 0
	}
	if uint64(len(data)) < uint64(n)+uint64(length) {
		return "", 0
	}
	return string(data[n : n+int(length)]), n + int(length)
}

// StrictImportList reads a core WASM binary's import section and returns every
// import entry, or an error. It is the validator's reader (cleat#4946 slice 2),
// and it exists because ScanWasmImports reports some malformed binaries as
// "requires nothing":
//
//   - a section whose declared size overruns the file is clamped to the file's
//     end, and the import section offset can then already sit at the clamp, so
//     the scan returns (nil, nil);
//   - an import-count LEB that does not decode returns (imports, nil), keeping
//     whatever was read before it;
//   - the entry loop stops at sectionEnd even when it has read fewer entries
//     than the declared count, with no error.
//
// A build path may tolerate those readings; a validator must not. "Requires
// nothing" is a verdict (exit 0), so a truncated binary must be exit 2 instead.
//
// ScanWasmImports is deliberately left unchanged: it feeds
// FindCleatOrphanedImports on real build artefacts, and tightening it would
// change build behaviour outside this slice.
//
// This reader uses readLEB128U32Strict rather than the tolerant package-level
// readLEB128U32 for the same reason. The tolerant decoder accepts a 5-byte LEB
// whose final byte carries bits above the u32 range (0x10..0x7f) and silently
// discards the overflow: `80 80 80 80 10` decodes as (0, 5). An import count
// read that way is zero, so a malformed section reads as "requires nothing" --
// the exact false green that this function's doc comment lists as its second
// reason to exist. The WebAssembly binary format caps a u32 at five bytes and
// requires the fifth byte's unused bits to be zero.
func StrictImportList(wasmBytes []byte) ([]ScannedImport, error) {
	if len(wasmBytes) < 8 {
		return nil, fmt.Errorf("WASM binary too short: %d bytes", len(wasmBytes))
	}
	if wasmBytes[0] != 0x00 || wasmBytes[1] != 0x61 ||
		wasmBytes[2] != 0x73 || wasmBytes[3] != 0x6d {
		return nil, fmt.Errorf("invalid WASM magic number")
	}
	version := binary.LittleEndian.Uint32(wasmBytes[4:8])
	if version != 1 {
		return nil, fmt.Errorf("unsupported WASM version: %d", version)
	}

	offset := 8
	var imports []ScannedImport
	sawImportSection := false

	for offset < len(wasmBytes) {
		sectionID := wasmBytes[offset]
		offset++

		sectionSize, n := readLEB128U32Strict(wasmBytes[offset:])
		if n == 0 {
			return nil, fmt.Errorf("invalid section size at offset %d", offset)
		}
		offset += n

		if uint64(offset)+uint64(sectionSize) > uint64(len(wasmBytes)) {
			return nil, fmt.Errorf("section %d declares %d bytes at offset %d but the file ends at %d",
				sectionID, sectionSize, offset, len(wasmBytes))
		}
		sectionEnd := offset + int(sectionSize)

		if sectionID != 2 {
			offset = sectionEnd
			continue
		}
		if sawImportSection {
			return nil, fmt.Errorf("more than one import section (a core module has at most one)")
		}
		sawImportSection = true

		importCount, n := readLEB128U32Strict(wasmBytes[offset:sectionEnd])
		if n == 0 {
			return nil, fmt.Errorf("the import section's count did not decode at offset %d", offset)
		}
		offset += n

		for i := uint32(0); i < importCount; i++ {
			if offset >= sectionEnd {
				return nil, fmt.Errorf("the import section ends before import %d of %d", i, importCount)
			}
			moduleStr, n := readNameStrict(wasmBytes[offset:sectionEnd])
			if n == 0 {
				return nil, fmt.Errorf("failed to read import module name at import %d of %d", i, importCount)
			}
			offset += n

			fieldStr, n := readNameStrict(wasmBytes[offset:sectionEnd])
			if n == 0 {
				return nil, fmt.Errorf("failed to read import field name at import %d of %d", i, importCount)
			}
			offset += n

			if offset >= sectionEnd {
				return nil, fmt.Errorf("truncated import entry %d of %d: no kind byte", i, importCount)
			}
			kind := wasmBytes[offset]
			offset++

			switch kind {
			case 0: // function: a type index
				_, n := readLEB128U32Strict(wasmBytes[offset:sectionEnd])
				if n == 0 {
					return nil, fmt.Errorf("truncated import entry %d of %d: the type index did not decode", i, importCount)
				}
				offset += n
			case 1: // table: a reference type byte, then limits
				// A table's descriptor is not a memory's. The binary format's
				// table type is `tabletype ::= reftype limits`
				// (https://webassembly.github.io/spec/core/binary/types.html):
				// the element reference type comes first, then the limits.
				// Reading the limits straight after the kind byte -- as a
				// memory import does -- took 0x70 or 0x6f for the flags and
				// left the real limits behind as trailing bytes, so a legal
				// module importing a table was refused and a truncated one
				// could be accepted (cleat#4973). Confirm the shape with
				// `wasm-tools parse` on
				// `(module (import "env" "tbl" (table 1 funcref)))`, whose
				// descriptor is 70 00 01.
				//
				// A reference type this reader does not model (0x6e anyref, or
				// the 0x63 form that carries a type index) and a limits flag
				// other than 0x00 or 0x01 are refused by name rather than
				// skipped: skipImportDesc skips a reference type because it only
				// has to find the next import, but this reader returns a verdict.
				if offset >= sectionEnd {
					return nil, fmt.Errorf("truncated import entry %d of %d: no table reference type", i, importCount)
				}
				reftype := wasmBytes[offset]
				offset++
				if reftype != 0x70 && reftype != 0x6f {
					return nil, fmt.Errorf("import entry %d of %d has table reference type 0x%02x; only funcref (0x70) and externref (0x6f) are read",
						i, importCount, reftype)
				}
				if offset >= sectionEnd {
					return nil, fmt.Errorf("truncated import entry %d of %d: no table limits flag", i, importCount)
				}
				flag := wasmBytes[offset]
				offset++
				if flag != 0x00 && flag != 0x01 {
					return nil, fmt.Errorf("import entry %d of %d has table limits flag 0x%02x; only 0x00 (minimum) and 0x01 (minimum and maximum) are read",
						i, importCount, flag)
				}
				_, n := readLEB128U32Strict(wasmBytes[offset:sectionEnd])
				if n == 0 {
					return nil, fmt.Errorf("truncated import entry %d of %d: the table limits minimum did not decode", i, importCount)
				}
				offset += n
				if flag == 0x01 {
					_, n = readLEB128U32Strict(wasmBytes[offset:sectionEnd])
					if n == 0 {
						return nil, fmt.Errorf("truncated import entry %d of %d: the table limits maximum did not decode", i, importCount)
					}
					offset += n
				}
			case 2: // memory: limits
				if offset >= sectionEnd {
					return nil, fmt.Errorf("truncated import entry %d of %d: no limits flag", i, importCount)
				}
				flag := wasmBytes[offset]
				offset++
				_, n := readLEB128U32Strict(wasmBytes[offset:sectionEnd])
				if n == 0 {
					return nil, fmt.Errorf("truncated import entry %d of %d: the limits minimum did not decode", i, importCount)
				}
				offset += n
				if flag == 0x01 {
					_, n = readLEB128U32Strict(wasmBytes[offset:sectionEnd])
					if n == 0 {
						return nil, fmt.Errorf("truncated import entry %d of %d: the limits maximum did not decode", i, importCount)
					}
					offset += n
				}
			case 3: // global: value type + mutability
				if offset+2 > sectionEnd {
					return nil, fmt.Errorf("truncated import entry %d of %d: no global type", i, importCount)
				}
				offset += 2
			default:
				return nil, fmt.Errorf("import entry %d of %d has unknown kind %d", i, importCount, kind)
			}

			imports = append(imports, ScannedImport{Module: moduleStr, Name: fieldStr, Kind: kind})
		}

		if offset != sectionEnd {
			return nil, fmt.Errorf("the import section has %d trailing bytes after %d imports", sectionEnd-offset, importCount)
		}
	}

	return imports, nil
}
