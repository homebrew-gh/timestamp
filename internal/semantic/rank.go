package semantic

import "sort"

// RRFK is the reciprocal rank fusion constant (SCHEMA §11.10).
const RRFK = 60

// Fuse merges ranked id lists: score = Σ 1/(RRFK + rank), rank from 1.
func Fuse(lists ...[]string) map[string]float64 {
	out := map[string]float64{}
	for _, l := range lists {
		for i, id := range l {
			out[id] += 1.0 / float64(RRFK+i+1)
		}
	}
	return out
}

// Scored is one candidate's best score.
type Scored struct {
	ID    string
	Score float64
}

// BestPassage scores each candidate by its best passage against q, keeping
// those at or above floor and, when margin > 0, within margin of the best
// candidate's score; best first (ties by id, larger first), at most max.
func BestPassage(q []float32, candidates []string, vecs map[string][][]float32, floor, margin float64, max int) []Scored {
	var out []Scored
	for _, id := range candidates {
		best, ok := -2.0, false
		for _, v := range vecs[id] {
			if s := Dot(q, v); s > best {
				best, ok = s, true
			}
		}
		if ok && best >= floor {
			out = append(out, Scored{ID: id, Score: best})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Score != out[j].Score {
			return out[i].Score > out[j].Score
		}
		return out[i].ID > out[j].ID
	})
	if margin > 0 && len(out) > 0 {
		cut := out[0].Score - margin
		n := 0
		for n < len(out) && out[n].Score >= cut {
			n++
		}
		out = out[:n]
	}
	if max > 0 && len(out) > max {
		out = out[:max]
	}
	return out
}

// Mean averages vectors and normalizes the result. It fails on an empty list.
func Mean(vs [][]float32) ([]float32, bool) {
	if len(vs) == 0 {
		return nil, false
	}
	sum := make([]float64, len(vs[0]))
	for _, v := range vs {
		if len(v) != len(sum) {
			return nil, false
		}
		for i, x := range v {
			sum[i] += float64(x)
		}
	}
	return Normalize(sum)
}
