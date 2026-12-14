package typescript

// interruptShapes is every endless shape in testdata/workflows/defer_kill_shapes.ts, as ABI entry names (cleat#4182).
// The acceptance test and the poll-gap measurement both read it, so a shape cannot be dropped from one and kept in the
// other. TestTypeScriptEveryEndlessShapeIsInTheTable fails when this list and the file disagree.
var interruptShapes = []string{
	"spin_loop",
	"spin_json",
	"spin_string",
	"spin_native",
	"spin_string_probe",
	"spin_string_big",
	"spin_concat",
	"spin_compare",
	"spin_bigint",
	"spin_spread",
	"spin_generic_receiver",
	"spin_json_parse_error",
	"spin_regex_scan",
	"spin_regex_backtrack",
	"spin_shift",
	"spin_join",
	"spin_split",
	"spin_sort",
	"spin_stringify",
	"spin_keys",
	"spin_indexof",
	"spin_typed_slice",
}
