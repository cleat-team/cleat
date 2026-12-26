package wasm

import (
	"fmt"
	"unicode/utf8"
)

// ComponentImport describes one top-level component import in binary order.
type ComponentImport struct {
	Module    string   // externname as written
	Sort      string   // instance, func, core-module, component, value, or type
	Functions []string // function exports of an instance type, in declaration order
}

const maxComponentTypeDepth = 100

// StrictComponentImportList reads top-level imports and the types needed to
// describe them. It checks section framing and the decoded productions, not
// full component validity. In particular it skips nested binaries and does
// not resolve types obtained through aliases to instance exports.
//
// Binary grammar: https://github.com/WebAssembly/component-model/blob/main/design/mvp/Binary.md
func StrictComponentImportList(b []byte) ([]ComponentImport, error) {
	if !HasComponentHeader(b) {
		return nil, fmt.Errorf("expected a component header (magic 00 61 73 6d, layer 01 00), got % x", b[:min(8, len(b))])
	}
	var imports []ComponentImport
	var types []componentType
	for offset := 8; offset < len(b); {
		id := b[offset]
		offset++
		size, n := readLEB128U32Strict(b[offset:])
		if n == 0 {
			return nil, fmt.Errorf("component section %d size did not decode at offset %d", id, offset)
		}
		offset += n
		if uint64(size) > uint64(len(b)-offset) {
			return nil, fmt.Errorf("component section %d declares %d bytes at offset %d but the file ends at %d", id, size, offset, len(b))
		}
		end := offset + int(size)
		d := componentDecoder{rest: b[offset:end], offset: offset}
		offset = end
		var section string
		var entry func()
		switch id {
		case 6:
			section = "alias"
			entry = func() {
				sort, target, depth, index := d.alias()
				if sort == 3 {
					t := componentType{kind: "type alias"}
					if target == 2 && depth == 0 {
						t = d.typeAt(types, index)
					}
					types = append(types, t)
				}
			}
		case 7:
			section = "type"
			entry = func() { types = append(types, d.defType(0)) }
		case 10:
			section = "import"
			entry = func() {
				name := d.externName()
				sort, index, equal := d.externType()
				imp := ComponentImport{Module: name, Sort: sort}
				switch sort {
				case "instance":
					t := d.typeAt(types, index)
					if t.kind != "instance" {
						d.fail("import %q names type index %d, which is a %s, not an instance type", name, index, t.kind)
					}
					imp.Functions = t.functions
				case "type":
					t := componentType{kind: "resource type"}
					if equal {
						t = d.typeAt(types, index)
					}
					types = append(types, t)
				}
				imports = append(imports, imp)
			}
		case 11:
			section = "export"
			entry = func() {
				d.externName()
				sort := d.sort()
				index := d.u32("export index")
				if d.present("export type annotation") {
					d.externType()
				}
				if sort == 3 {
					types = append(types, d.typeAt(types, index))
				}
			}
		default:
			continue
		}
		d.vector(section, entry)
		if d.err != nil {
			return nil, fmt.Errorf("component %s section: %w", section, d.err)
		}
		if len(d.rest) != 0 {
			return nil, fmt.Errorf("component %s section has %d trailing bytes at offset %d", section, len(d.rest), d.offset)
		}
	}
	return imports, nil
}

type componentType struct {
	kind      string
	functions []string
}

// The decoder records the first error and stops consuming bytes. Section
// bounds apply to every read, including nested vectors and names.
type componentDecoder struct {
	rest   []byte
	offset int
	err    error
}

func (d *componentDecoder) fail(format string, args ...any) {
	if d.err == nil {
		d.err = fmt.Errorf("%s at offset %d", fmt.Sprintf(format, args...), d.offset)
	}
}

func (d *componentDecoder) advance(n int) {
	d.offset += n
	d.rest = d.rest[n:]
}

func (d *componentDecoder) byte(what string) byte {
	if d.err != nil {
		return 0
	}
	if len(d.rest) == 0 {
		d.fail("missing %s", what)
		return 0
	}
	b := d.rest[0]
	d.advance(1)
	return b
}

func (d *componentDecoder) u32(what string) uint32 {
	if d.err != nil {
		return 0
	}
	v, n := readLEB128U32Strict(d.rest)
	if n == 0 {
		d.fail("%s did not decode", what)
		return 0
	}
	d.advance(n)
	return v
}

func (d *componentDecoder) name(what string) string {
	if d.err != nil {
		return ""
	}
	s, n := readNameStrict(d.rest)
	if n == 0 || !utf8.ValidString(s) {
		d.fail("%s did not decode as a UTF-8 name", what)
		return ""
	}
	d.advance(n)
	return s
}

func (d *componentDecoder) vector(what string, read func()) {
	count := d.u32(what + " count")
	for i := uint32(0); i < count && d.err == nil; i++ {
		if len(d.rest) == 0 {
			d.fail("ends before %s %d of %d", what, i+1, count)
			break
		}
		read()
		if d.err != nil {
			d.err = fmt.Errorf("%s %d of %d: %w", what, i+1, count, d.err)
		}
	}
}

func (d *componentDecoder) present(what string) bool {
	tag := d.byte(what)
	if tag > 1 {
		d.fail("unknown %s presence byte 0x%02x", what, tag)
	}
	return tag == 1
}

func (d *componentDecoder) expect(want byte, what string) {
	if got := d.byte(what); got != want {
		d.fail("invalid %s 0x%02x, expected 0x%02x", what, got, want)
	}
}

func (d *componentDecoder) externName() string {
	tag := d.byte("nameattributes tag")
	if tag > 2 {
		d.fail("unknown component nameattributes tag 0x%02x", tag)
		return ""
	}
	name := d.name("externname")
	if tag == 2 {
		d.vector("name attribute", func() {
			if tag := d.byte("attribute tag"); tag > 2 {
				d.fail("unknown component attribute tag 0x%02x", tag)
			}
			d.name("attribute value")
		})
	}
	return name
}

func (d *componentDecoder) sort() byte {
	tag := d.byte("sort tag")
	switch {
	case tag == 0:
		core := d.byte("core sort tag")
		if core > 4 && (core < 0x10 || core > 0x12) {
			d.fail("unknown core sort tag 0x%02x", core)
		}
	case tag > 5:
		d.fail("unknown component sort tag 0x%02x", tag)
	}
	return tag
}

func (d *componentDecoder) alias() (sort, target byte, depth, index uint32) {
	sort = d.sort()
	target = d.byte("alias target tag")
	switch target {
	case 0, 1:
		d.u32("alias instance index")
		d.name("aliased export name")
	case 2:
		depth = d.u32("outer alias depth")
		index = d.u32("outer alias index")
	default:
		d.fail("unknown component alias target tag 0x%02x", target)
	}
	return
}

func (d *componentDecoder) typeAt(types []componentType, index uint32) componentType {
	if uint64(index) >= uint64(len(types)) {
		d.fail("type index %d is out of range (type space has %d entries)", index, len(types))
		return componentType{}
	}
	return types[index]
}

func (d *componentDecoder) externType() (sort string, index uint32, equal bool) {
	switch tag := d.byte("externtype tag"); tag {
	case 0:
		// 00 11 denotes a core module. Core funcs have no externtype
		// production in the component binary grammar.
		d.expect(0x11, "core externtype sort (core module)")
		return "core-module", d.u32("core module type index"), false
	case 1:
		return "func", d.u32("function type index"), false
	case 2:
		if d.present("value bound") {
			d.valType()
		} else {
			d.u32("value index")
		}
		return "value", 0, false
	case 3:
		if d.present("type bound") {
			return "type", 0, false // sub resource
		}
		return "type", d.u32("equal type index"), true
	case 4:
		return "component", d.u32("component type index"), false
	case 5:
		return "instance", d.u32("instance type index"), false
	default:
		d.fail("unknown component externtype tag 0x%02x", tag)
		return "", 0, false
	}
}

func (d *componentDecoder) labelType() {
	d.name("label")
	d.valType()
}

func (d *componentDecoder) optionalValType() {
	if d.present("value type") {
		d.valType()
	}
}

func (d *componentDecoder) valType() {
	if d.err != nil {
		return
	}
	v, n := readLEB128S33Strict(d.rest)
	if n == 0 {
		d.fail("component value type did not decode")
		return
	}
	if v < 0 && (n != 1 || !componentPrimitive(d.rest[0])) {
		d.fail("unsupported component value type %d", v)
		return
	}
	d.advance(n)
}

func componentPrimitive(tag byte) bool {
	return tag >= 0x73 && tag <= 0x7f || tag == 0x64
}

// A signed 33-bit LEB fits a u32 index or a negative type opcode.
// The fifth byte has five payload bits and two sign-extension bits.
func readLEB128S33Strict(b []byte) (int64, int) {
	var v int64
	for i := 0; i < min(len(b), 5); i++ {
		part := b[i]
		if i == 4 && part > 0x0f && (part < 0x70 || part > 0x7f) {
			break
		}
		shift := 7 * (i + 1)
		v |= int64(part&0x7f) << (shift - 7)
		if part&0x80 == 0 {
			if part&0x40 != 0 {
				v -= int64(1) << shift
			}
			return v, i + 1
		}
	}
	return 0, 0
}

func (d *componentDecoder) defType(depth int) componentType {
	if depth >= maxComponentTypeDepth {
		d.fail("a component type reaches nesting limit %d", maxComponentTypeDepth)
		return componentType{}
	}
	tag := d.byte("deftype tag")
	switch tag {
	case 0x72, 0x62: // record or union
		d.vector("field", d.labelType)
	case 0x71: // variant
		d.vector("variant case", func() {
			d.name("case label")
			d.optionalValType()
			d.expect(0, "variant case terminator")
		})
	case 0x70, 0x6b: // list or option
		d.valType()
	case 0x67: // fixed-size list
		d.valType()
		d.u32("list length")
	case 0x6f:
		d.vector("tuple element", d.valType)
	case 0x6e, 0x6d:
		d.vector("label", func() { d.name("label") })
	case 0x6a:
		d.optionalValType()
		d.optionalValType()
	case 0x69, 0x68:
		d.u32("handle type index")
	case 0x66, 0x65:
		d.optionalValType()
	case 0x63:
		d.valType()
		d.valType()
	case 0x40, 0x43:
		d.vector("function parameter", d.labelType)
		if d.present("function result list") {
			d.expect(0, "empty function result list")
		} else {
			d.valType()
		}
		return componentType{kind: "function type"}
	case 0x41, 0x42:
		return d.aggregateType(tag == 0x41, depth)
	case 0x3f:
		switch rep := d.byte("resource representation"); rep {
		case 0x63, 0x64:
			d.fail("resourcetype of a core reference type is not read (tag 0x%02x)", rep)
		case 0x7b, 0x7c, 0x7d, 0x7e, 0x7f:
			// Single-byte numeric and vector representations.
		default:
			d.fail("unsupported resource representation tag 0x%02x", rep)
		}
		if d.present("resource destructor") {
			d.u32("destructor function index")
		}
		return componentType{kind: "resource type"}
	default:
		if !componentPrimitive(tag) {
			d.fail("unsupported component deftype tag 0x%02x", tag)
		}
	}
	return componentType{kind: "value type"}
}

func (d *componentDecoder) aggregateType(component bool, depth int) componentType {
	t := componentType{kind: "instance"}
	if component {
		t.kind = "component type"
	}
	d.vector(t.kind+" declaration", func() {
		switch tag := d.byte("declaration tag"); tag {
		case 0:
			d.fail("a core type declaration inside an instance or component type is not read")
		case 1:
			d.defType(depth + 1)
		case 2:
			d.alias()
		case 3:
			if !component {
				d.fail("an import declaration inside an instance type is not read")
			}
			d.externName()
			d.externType()
		case 4:
			name := d.externName()
			sort, _, _ := d.externType()
			if !component && sort == "func" {
				if name == "" {
					d.fail("empty instance function export name")
				}
				t.functions = append(t.functions, name)
			}
		default:
			d.fail("unsupported %s declaration tag 0x%02x", t.kind, tag)
		}
	})
	return t
}
