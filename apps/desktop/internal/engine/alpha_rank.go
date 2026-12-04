package engine

import (
	"cmp"
	"context"
	"math"
	"math/bits"
	"slices"
)

func rankTreeWork(rows int) int64 { return 4 * int64(bits.Len(uint(rows))) }

func useRankTree(rows, window int) bool {
	return rows <= min(maxAlphaSessions, rankRowMask+1) &&
		int64(rows-window+1)*int64(window) > int64(rows)*rankTreeWork(rows)
}

func alphaRankValue(less, ties, window int) float64 {
	return (float64(less) + float64(ties+1)/2) / float64(window)
}

func alphaScanRank(column []float64, cols, window, end int) float64 {
	current := column[end]
	less, ties := 0, 1
	for i := end - (window-1)*cols; i < end; i += cols {
		v := column[i]
		if !Finite(v) {
			return math.NaN()
		}
		if v < current {
			less++
		} else if v == current {
			ties++
		}
	}
	return alphaRankValue(less, ties, window)
}

// The largest panel has 5,000 rows, which fit in the low 13 bits of a key.
const rankRowMask = 1<<13 - 1

type alphaRankCount struct {
	frequency uint16
	prefix    uint16 // Fenwick tree partial sum, at most one vote per row.
}

// alphaRollingRank numbers distinct finite values in order for one instrument
// at a time. Only rows in the trailing window contribute to the counts.
func alphaRollingRank(ctx context.Context, cols, window int, column, out []float64) error {
	rows := len(column) / cols
	ordered := make([]uint64, 0, rows)
	ranks := make([]uint16, rows)
	counts := make([]alphaRankCount, rows+1)
	missing := math.NaN()
	for col := range cols {
		if err := ctx.Err(); err != nil {
			return err
		}
		ordered = ordered[:0]
		clear(ranks)
		for row := range rows {
			v := column[row*cols+col]
			if !Finite(v) {
				continue
			}
			if v == 0 {
				v = 0 // The two signed zeros contribute to the same rank.
			}
			ordered = append(ordered, alphaExtremumOrder(v)&^rankRowMask|uint64(row))
		}
		slices.Sort(ordered)
		valueAt := func(key uint64) float64 { return column[int(key&rankRowMask)*cols+col] }
		distinct := 0
		for first := 0; first < len(ordered); {
			last := first + 1
			bucket := ordered[first] &^ rankRowMask
			for last < len(ordered) && ordered[last]&^rankRowMask == bucket {
				last++
			}
			// Recover the full ordering when different values have the same prefix.
			entries := ordered[first:last]
			if len(entries) > 1 {
				slices.SortFunc(entries, func(a, b uint64) int { return cmp.Compare(valueAt(a), valueAt(b)) })
			}
			var previous float64
			for i, key := range entries {
				v := valueAt(key)
				if i == 0 || v != previous {
					distinct++
				}
				previous = v
				ranks[key&rankRowMask] = uint16(distinct)
			}
			first = last
		}
		clear(counts[:distinct+1])
		ready := window - 1
		for row, coordinate := range ranks {
			rank := int(coordinate)
			if row >= window {
				if expired := int(ranks[row-window]); expired != 0 {
					counts[expired].frequency--
					for i := expired; i <= distinct; i += i & -i {
						counts[i].prefix--
					}
				}
			}
			if rank == 0 {
				ready = row + window
			} else {
				counts[rank].frequency++
				for i := rank; i <= distinct; i += i & -i {
					counts[i].prefix++
				}
			}
			value := missing
			if row >= ready {
				less := 0
				for i := rank - 1; i > 0; i &= i - 1 {
					less += int(counts[i].prefix)
				}
				value = alphaRankValue(less, int(counts[rank].frequency), window)
			}
			out[row*cols+col] = value
		}
	}
	return ctx.Err()
}
