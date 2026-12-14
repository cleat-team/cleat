package wasm

import "testing"

func leb(b ...byte) []byte { return b }

func section(id byte, body ...byte) []byte {
	return append(append([]byte{id}, byte(len(body))), body...)
}

func TestCountMemories(t *testing.T) {
	hdr := []byte{0, 'a', 's', 'm', 1, 0, 0, 0}
	mod := func(secs ...[]byte) []byte {
		out := append([]byte{}, hdr...)
		for _, s := range secs {
			out = append(out, s...)
		}
		return out
	}
	imp := func(kind byte, desc ...byte) []byte {
		return section(2, append([]byte{1, 1, 'e', 1, 'x', kind}, desc...)...)
	}
	cases := []struct {
		name string
		wasm []byte
		want int
	}{
		{"none", mod(), 0},
		{"one defined", mod(section(5, 1, 0, 1)), 1},
		{"two defined", mod(section(5, 2, 0, 1, 0, 1)), 2},
		{"one imported", mod(imp(2, 0, 1)), 1},
		{"one imported with a max, one defined", mod(imp(2, 1, 1, 2), section(5, 1, 0, 1)), 2},
		{"a func import is not a memory", mod(imp(0, 0), section(5, 1, 0, 1)), 1},
		{"a table import is not a memory", mod(imp(1, 0x70, 0, 1), section(5, 1, 0, 1)), 1},
		{"a global import is not a memory", mod(imp(3, 0x7f, 0), section(5, 1, 0, 1)), 1},
	}
	for _, c := range cases {
		got, err := CountMemories(c.wasm)
		if err != nil || got != c.want {
			t.Errorf("%s: CountMemories = %d, %v; want %d", c.name, got, err, c.want)
		}
	}
	for name, bad := range map[string][]byte{
		"not wasm":           []byte("hello world, not wasm"),
		"truncated section":  append(append([]byte{}, hdr...), 5, 40, 1),
		"an unknown import":  mod(imp(9)),
		"a truncated import": mod(section(2, 1, 1, 'e')),
	} {
		if n, err := CountMemories(bad); err == nil {
			t.Errorf("%s: CountMemories = %d, nil; want an error (a caller treats it as more than one memory)", name, n)
		}
	}
}
