package traffic

import "slices"

// History is how many windows back the traffic of the present depends on.
const History = 2 * activeWindows

// cursor goes through the parts of some routes in the order in which they end. It
// is not safe for concurrent use.
type cursor struct {
	model   *Model
	routes  []*route
	started bool
	next    int64  // the first window that has not been worked out
	parts   []part // the ones that begin before it and are not taken yet
}

// advance works out all windows up to the one given. After a break, what happened
// more than a minute ago is left out.
func (c *cursor) advance(window int64) {
	if window < c.next && c.started {
		return
	}
	if !c.started || window-c.next > reach {
		c.started, c.next, c.parts = true, window-reach, nil
	}
	for ; c.next <= window; c.next++ {
		for _, r := range c.routes {
			c.parts = c.model.window(r, c.next, c.parts)
		}
	}
	slices.SortStableFunc(c.parts, func(a, b part) int { return a.end.Compare(b.end) })
}
