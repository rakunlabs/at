package nodes

// withDataAlias makes a step's input available as "data". The editor draws the
// input of Loop, Conditional and Template as "input", so graphs saved there
// deliver it under that name while the documentation, and most expressions,
// use "data". "input" stays available for graphs written against it.
func withDataAlias(inputs map[string]any) map[string]any {
	value, ok := inputs["input"]
	if _, exists := inputs["data"]; exists || !ok {
		return inputs
	}
	out := make(map[string]any, len(inputs)+1)
	for k, v := range inputs {
		out[k] = v
	}
	out["data"] = value
	return out
}
