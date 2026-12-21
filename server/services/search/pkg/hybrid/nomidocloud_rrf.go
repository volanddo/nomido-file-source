package hybrid

// RRFK is the Reciprocal Rank Fusion smoothing constant.
const RRFK = 60

// Fuse combines ranked ID lists with Reciprocal Rank Fusion: sum 1 / (RRFK + rank),
// where rank starts at 1 and duplicates within a single list count once at their best rank.
func Fuse(lists ...[]string) map[string]float64 {
	scores := make(map[string]float64)
	for _, list := range lists {
		if len(list) == 0 {
			continue
		}
		seen := make(map[string]struct{}, len(list))
		rank := 0
		for _, id := range list {
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			rank++
			scores[id] += 1.0 / float64(RRFK+rank)
		}
	}
	return scores
}
