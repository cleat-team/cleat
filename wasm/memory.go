package wasm

import "fmt"

// ReadMemoryInitialPages reads the initial (minimum) memory pages required by
// a WASM binary. It checks the memory section (section ID 5) for directly defined
// memories and the import section (section ID 2) for imported memories. Returns 0
// if no memory requirement is found.
//
// NOTE: This reads the initial/minimum pages from the WASM declaration, not the
// maximum. Runtime enforcement via wazero's WithMemoryLimitPages is the actual
// security boundary. The claim-time check here is an early-advisory filter only.
func ReadMemoryInitialPages(wasmBytes []byte) uint32 {
	minPages, _ := readMemorySectionMin(wasmBytes)
	if minPages > 0 {
		return minPages
	}
	importedMin, _ := readImportedMemoryMin(wasmBytes)
	return importedMin
}

// readMemorySectionMin reads the minimum memory pages from the WASM memory
// section (section ID 5). Returns 0 if there is no memory section.
func readMemorySectionMin(wasmBytes []byte) (uint32, error) {
	if len(wasmBytes) < 8 {
		return 0, fmt.Errorf("WASM binary too short")
	}
	if !hasWasmHeader(wasmBytes) {
		return 0, fmt.Errorf("not a valid WASM binary")
	}
	offset := 8
	for offset < len(wasmBytes) {
		sectionID := wasmBytes[offset]
		offset++
		if offset >= len(wasmBytes) {
			return 0, fmt.Errorf("truncated WASM: section size missing")
		}
		size, n := decodeULEB128(wasmBytes[offset:])
		if n <= 0 {
			return 0, fmt.Errorf("corrupt WASM: failed to decode section size at offset %d", offset)
		}
		offset += n
		if int(size) > len(wasmBytes)-offset {
			return 0, fmt.Errorf("corrupt WASM: section size overflows binary")
		}
		sectionEnd := offset + int(size)
		if sectionID != 5 {
			offset = sectionEnd
			continue
		}
		count, nn := decodeULEB128(wasmBytes[offset:])
		if nn <= 0 {
			return 0, fmt.Errorf("corrupt WASM memory section: failed to decode count")
		}
		offset += nn
		if count == 0 {
			return 0, nil
		}
		// Read the first memory entry's initial (minimum) pages.
		_, nn = decodeULEB128(wasmBytes[offset:]) // flags
		if nn <= 0 {
			return 0, fmt.Errorf("corrupt WASM memory section: bad flags")
		}
		offset += nn
		var initialPages uint32
		initialPages, nn = decodeULEB128(wasmBytes[offset:])
		if nn <= 0 {
			return 0, fmt.Errorf("corrupt WASM memory section: bad initial pages")
		}
		return initialPages, nil
	}
	return 0, nil
}

// readImportedMemoryMin checks the import section (section ID 2) for imported
// memory and returns its minimum pages. Returns 0 if no memory import is found.
func readImportedMemoryMin(wasmBytes []byte) (uint32, error) {
	if len(wasmBytes) < 8 {
		return 0, fmt.Errorf("WASM binary too short")
	}
	if !hasWasmHeader(wasmBytes) {
		return 0, fmt.Errorf("not a valid WASM binary")
	}
	offset := 8
	for offset < len(wasmBytes) {
		sectionID := wasmBytes[offset]
		offset++
		size, n := decodeULEB128(wasmBytes[offset:])
		if n <= 0 {
			return 0, fmt.Errorf("corrupt WASM: failed to decode section size")
		}
		offset += n
		if int(size) > len(wasmBytes)-offset {
			return 0, fmt.Errorf("corrupt WASM: import section size overflows")
		}
		sectionEnd := offset + int(size)
		if sectionID != 2 {
			offset = sectionEnd
			continue
		}
		count, nn := decodeULEB128(wasmBytes[offset:])
		if nn <= 0 {
			return 0, fmt.Errorf("corrupt WASM import section: bad count")
		}
		offset += nn
		for i := uint32(0); i < count; i++ {
			// Module name.
			nameLen, nn := decodeULEB128(wasmBytes[offset:])
			if nn <= 0 {
				return 0, fmt.Errorf("corrupt WASM import %d: bad module name length", i)
			}
			offset += nn
			if offset+int(nameLen) > sectionEnd {
				return 0, fmt.Errorf("corrupt WASM import %d: module name overflow", i)
			}
			offset += int(nameLen)
			// Field name.
			fieldLen, nn := decodeULEB128(wasmBytes[offset:])
			if nn <= 0 {
				return 0, fmt.Errorf("corrupt WASM import %d: bad field name length", i)
			}
			offset += nn
			if offset+int(fieldLen) > sectionEnd {
				return 0, fmt.Errorf("corrupt WASM import %d: field name overflow", i)
			}
			offset += int(fieldLen)
			if offset >= sectionEnd {
				return 0, fmt.Errorf("corrupt WASM import %d: missing kind", i)
			}
			kind := wasmBytes[offset]
			offset++
			if kind == 2 {
				// Memory import: read pages.
				_, nn := decodeULEB128(wasmBytes[offset:]) // flags
				if nn <= 0 {
					return 0, fmt.Errorf("corrupt WASM import %d: bad memory flags", i)
				}
				offset += nn
				var initialPages uint32
				initialPages, nn = decodeULEB128(wasmBytes[offset:]) // min
				if nn <= 0 {
					return 0, fmt.Errorf("corrupt WASM import %d: bad memory min", i)
				}
				return initialPages, nil
			}
			// Skip non-memory import descriptors.
			switch kind {
			case 0: // func
				if _, nn := decodeULEB128(wasmBytes[offset:]); nn <= 0 {
					return 0, fmt.Errorf("corrupt WASM import %d: bad func type index", i)
				}
				offset += nn
			case 1: // table
				offset++
				tFlags, nn := decodeULEB128(wasmBytes[offset:])
				if nn <= 0 {
					return 0, fmt.Errorf("corrupt WASM import %d: bad table flags", i)
				}
				offset += nn
				if _, nn := decodeULEB128(wasmBytes[offset:]); nn <= 0 {
					return 0, fmt.Errorf("corrupt WASM import %d: bad table min", i)
				}
				offset += nn
				if tFlags&0x01 != 0 {
					if _, nn := decodeULEB128(wasmBytes[offset:]); nn <= 0 {
						return 0, fmt.Errorf("corrupt WASM import %d: bad table max", i)
					}
					offset += nn
				}
			case 3: // global
				offset += 2
			}
		}
		return 0, nil
	}
	return 0, nil
}

// CountMemories returns how many linear memories a core module has: those it imports plus those its memory section defines (cleat#4426). The residency charge reads
// only the memory exported as "memory", so a module with more than one must not be charged from that one alone. An error means the module could not be read, and a caller
// charging by memory size must treat it as "more than one".
//
// Not modelled: the custom-page-sizes limits flag (0x08) and GC-typed global imports. A module using either most likely ends in an error here, which the caller treats
// as "more than one" and so charges the table figure; that is the intended failure direction, and neither feature is produced by the toolchains cleat builds with.
func CountMemories(wasmBytes []byte) (int, error) {
	if len(wasmBytes) < 8 || !hasWasmHeader(wasmBytes) {
		return 0, fmt.Errorf("not a valid WASM binary")
	}
	total := 0
	offset := 8
	for offset < len(wasmBytes) {
		sectionID := wasmBytes[offset]
		offset++
		size, n := decodeULEB128(wasmBytes[offset:])
		if n <= 0 {
			return 0, fmt.Errorf("corrupt WASM: bad section size")
		}
		offset += n
		if int(size) > len(wasmBytes)-offset {
			return 0, fmt.Errorf("corrupt WASM: section size overflows binary")
		}
		end := offset + int(size)
		sec := wasmBytes[offset:end]
		offset = end
		switch sectionID {
		case 5: // memory section: a count, then that many memories
			count, nn := decodeULEB128(sec)
			if nn <= 0 {
				return 0, fmt.Errorf("corrupt WASM memory section: bad count")
			}
			total += int(count)
		case 2: // import section
			count, nn := decodeULEB128(sec)
			if nn <= 0 {
				return 0, fmt.Errorf("corrupt WASM import section: bad count")
			}
			p := nn
			skipLEB := func() bool {
				_, k := decodeULEB128(sec[min(p, len(sec)):])
				if k <= 0 {
					return false
				}
				p += k
				return true
			}
			skipName := func() bool {
				l, k := decodeULEB128(sec[min(p, len(sec)):])
				if k <= 0 || p+k+int(l) > len(sec) {
					return false
				}
				p += k + int(l)
				return true
			}
			for i := uint32(0); i < count; i++ {
				// module name, then field name: two different strings in sequence.
				modOK := skipName()
				fieldOK := modOK && skipName()
				if !fieldOK || p >= len(sec) {
					return 0, fmt.Errorf("corrupt WASM import %d", i)
				}
				kind := sec[p]
				p++
				ok := true
				switch kind {
				case 0: // func: type index
					ok = skipLEB()
				case 1: // table: reftype, limits
					p++
					if p > len(sec) {
						ok = false
						break
					}
					flags := sec[min(p, len(sec)-1)]
					p++
					ok = skipLEB()
					if ok && flags&1 != 0 {
						ok = skipLEB()
					}
				case 2: // memory: limits
					total++
					if p >= len(sec) {
						ok = false
						break
					}
					flags := sec[p]
					p++
					ok = skipLEB()
					if ok && flags&1 != 0 {
						ok = skipLEB()
					}
				case 3: // global: valtype, mutability
					p += 2
				case 4: // tag: attribute, type index
					p++
					ok = skipLEB()
				default:
					ok = false
				}
				if !ok || p > len(sec) {
					return 0, fmt.Errorf("corrupt or unsupported WASM import %d (kind %d)", i, kind)
				}
			}
		}
	}
	return total, nil
}
