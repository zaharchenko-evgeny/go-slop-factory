package ui

import "sync"

// maxFactWorkers bounds concurrent per-task fact reads. One ReadPR is several sequential
// HTTP round-trips to the code host, so the bound trades poll latency against GitHub's
// secondary limit (100 concurrent requests). Measured here: 8 workers kept 19 tasks at
// ~2.7s warm, 16 brings the same poll to ~1.8s.
const maxFactWorkers = 16

// forEachBounded calls fn for every index 0..n-1 on at most limit goroutines and
// waits for all of them. Callers keep output order by writing to a pre-sized slice.
func forEachBounded(n, limit int, fn func(i int)) {
	if n == 0 {
		return
	}
	if limit > n {
		limit = n
	}
	sem := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			fn(i)
		}(i)
	}
	wg.Wait()
}
