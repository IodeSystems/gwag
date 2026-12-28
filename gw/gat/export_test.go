package gat

// SetFastBind turns the fast path (fast_bind.go) on or off for ops
// registered after it; it returns the previous setting.
func SetFastBind(on bool) bool {
	old := fastBind
	fastBind = on
	return old
}

// FastBound reports whether op operationID on g takes the fast path.
func FastBound(g *Gateway, operationID string) bool {
	for _, c := range g.captured {
		if c.op.OperationID == operationID {
			return c.fast
		}
	}
	return false
}
