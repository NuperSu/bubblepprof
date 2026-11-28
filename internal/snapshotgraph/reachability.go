package snapshotgraph

import "context"

// ReachableFrom walks the graph iteratively starting from each root and
// returns the set of object IDs reachable from any of them. It handles
// cycles, self-edges, and shared objects. Invalid object IDs in roots
// or in Children edges are skipped rather than panicking.
func ReachableFrom(g *Graph, roots []RootRef) map[ObjectID]struct{} {
	reachable, _ := ReachableFromContext(context.Background(), g, roots)
	return reachable
}

// ReachableFromContext walks from the union of the supplied root sets.
// Cancellation returns an error without a partial set.
func ReachableFromContext(ctx context.Context, g *Graph, rootSets ...[]RootRef) (map[ObjectID]struct{}, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if g == nil {
		return map[ObjectID]struct{}{}, nil
	}
	const checkEvery = 1024
	rootHint := 0
	for i, roots := range rootSets {
		if i%checkEvery == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		rootHint += min(len(roots), len(g.Objects)-rootHint)
	}

	reachable := make(map[ObjectID]struct{}, rootHint)
	queue := make([]ObjectID, 0, rootHint)
	add := func(id ObjectID) {
		if g.validID(id) {
			if _, ok := reachable[id]; !ok {
				reachable[id] = struct{}{}
				queue = append(queue, id)
			}
		}
	}

	for i, roots := range rootSets {
		if i%checkEvery == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		for j, r := range roots {
			if j%checkEvery == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			add(r.ObjectID)
		}
	}

	for head := 0; head < len(queue); head++ {
		if head%checkEvery == 0 {
			if err := ctx.Err(); err != nil {
				return nil, err
			}
		}
		for i, child := range g.Objects[queue[head]].Children {
			if i > 0 && i%checkEvery == 0 {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
			}
			add(child)
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return reachable, nil
}
