package datagen

// matching gives slots a candidate each, so that no two have the same one. A
// slot may move to another of its candidates to make room for a later one
// (augmenting paths for bipartite matching), so a slot fails only when no
// choice of all of them would do.
type matching[T comparable] struct {
	candidates [][]T
	holder     map[T]int // slot by candidate
}

// assign adds a slot, which prefers the first of its candidates. It returns
// false, and changes nothing, when there is no candidate for it.
func (m *matching[T]) assign(candidates []T) bool {
	m.candidates = append(m.candidates, candidates)
	if m.place(len(m.candidates)-1, map[T]bool{}) {
		return true
	}
	m.candidates = m.candidates[:len(m.candidates)-1]
	return false
}

func (m *matching[T]) place(slot int, tried map[T]bool) bool {
	for _, c := range m.candidates[slot] {
		if _, taken := m.holder[c]; !taken {
			m.holder[c] = slot
			return true
		}
	}
	for _, c := range m.candidates[slot] {
		if tried[c] {
			continue
		}
		tried[c] = true
		if m.place(m.holder[c], tried) {
			m.holder[c] = slot
			return true
		}
	}
	return false
}
