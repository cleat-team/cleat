package main

// endpointsFor builds the declaration map a test wants from the name -> base
// URL map the tests used before serviceDecl existed. Each entry is the record
// parseServiceEndpoints produces for a --service-endpoints entry: legacy,
// grants open, no path template, no operations list.
func endpointsFor(m map[string]string) map[string]serviceDecl {
	out := make(map[string]serviceDecl, len(m))
	for name, base := range m {
		out[name] = serviceDecl{base: base, grants: serviceGrantsOpen, legacy: true}
	}
	return out
}
