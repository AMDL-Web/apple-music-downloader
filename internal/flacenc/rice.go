package flacenc

import "math/bits"

const (
	riceMethod4Bit = 0
	riceMethod5Bit = 1
	riceEscape4    = 15
	riceEscape5    = 31
	riceMaxParam4  = 14
	riceMaxParam5  = 30
	riceMaxRawBits = 31
)

func zigzag32(r int32) uint64 {
	return uint64(uint32((r << 1) ^ (r >> 31)))
}

type partPlan struct {
	escape  bool
	param   uint8
	rawBits uint8
	payload int
}

type riceScratch struct {
	zzSum []uint64
	maxU  []uint64
	cur   []partPlan
	plans []partPlan
}

func (s *riceScratch) ensure(parts int) {
	if cap(s.zzSum) < parts {
		s.zzSum = make([]uint64, parts)
	}
	s.zzSum = s.zzSum[:parts]
	if cap(s.maxU) < parts {
		s.maxU = make([]uint64, parts)
	}
	s.maxU = s.maxU[:parts]
	if cap(s.cur) < parts {
		s.cur = make([]partPlan, parts)
	}
	s.cur = s.cur[:parts]
	if cap(s.plans) < parts {
		s.plans = make([]partPlan, parts)
	}
}

func feasiblePartitionOrder(blockSize, predOrder, maxPartOrder int) int {
	if maxPartOrder > maxPartitionOrder {
		maxPartOrder = maxPartitionOrder
	}
	pmax := 0
	for po := 1; po <= maxPartOrder; po++ {
		if blockSize%(1<<uint(po)) != 0 {
			break
		}
		partLen := blockSize >> uint(po)
		if partLen <= predOrder || partLen == 0 {
			break
		}
		pmax = po
	}
	return pmax
}

func estimateRiceBits(zzSum uint64, n int) int {
	if n <= 0 {
		return 0
	}
	mean := zzSum / uint64(n)
	if mean == 0 {
		return n + int(zzSum)
	}
	k := bits.Len64(mean) - 1
	if k > riceMaxParam5 {
		k = riceMaxParam5
	}
	if k == 0 {
		return n + int(zzSum)
	}
	qEst := zzSum >> uint(k)
	half := uint64(n) >> 1
	if qEst >= half {
		qEst -= half
	} else {
		qEst >>= 1
	}
	return n*(1+k) + int(qEst)
}

func estimatePartitionPlan(zzSum, maxU uint64, n int) partPlan {
	if n <= 0 {
		return partPlan{}
	}
	// Optimal geometric Rice parameter satisfies 2^k ≈ ln(2) * (zzSum / n).
	// Using 11/16 = 0.6875 ≈ ln(2) = 0.6931 picks the exact optimum almost always.
	est := 0
	if scaled := (zzSum * 11) / (uint64(n) * 16); scaled > 0 {
		est = bits.Len64(scaled) - 1
	}
	if est > riceMaxParam5 {
		est = riceMaxParam5
	}

	var riceBits int
	if est == 0 {
		riceBits = n + int(zzSum)
	} else {
		qEst := zzSum >> uint(est)
		half := uint64(n) >> 1
		if qEst >= half {
			qEst -= half
		} else {
			qEst >>= 1
		}
		riceBits = n*(1+est) + int(qEst)
	}

	if raw := bits.Len64(maxU); raw <= riceMaxRawBits {
		escBits := 5 + raw*n
		if escBits < riceBits {
			return partPlan{escape: true, rawBits: uint8(raw), payload: escBits}
		}
	}
	return partPlan{param: uint8(est), payload: riceBits}
}

// planRiceFast selects the best partition order in a single SIMD pass over res
// (computing zzSum and maxU per finest partition, then merging upward).
// It returns (bestPO, estimatedTotalBits) and leaves the finest stats merged
// cleanly; call refineRicePlan on the winning subframe to obtain exact per-partition
// parameters and bit counts before writing.
func planRiceFast(res []int32, blockSize, predOrder, maxPartOrder int, sc *riceScratch) (bestPO int, estTotalBits int) {
	pmax := feasiblePartitionOrder(blockSize, predOrder, maxPartOrder)
	partsMax := 1 << uint(pmax)
	sc.ensure(partsMax)

	partLen := blockSize >> uint(pmax)
	idx := 0
	for p := range partsMax {
		n := partLen
		if p == 0 {
			n -= predOrder
		}
		if n > 0 {
			sc.zzSum[p], sc.maxU[p] = riceFinestStats(res[idx : idx+n])
			idx += n
		} else {
			sc.zzSum[p], sc.maxU[p] = 0, 0
		}
	}

	bestTotal := int(^uint(0) >> 1)
	bestPO = 0
	for po := pmax; po >= 0; po-- {
		parts := 1 << uint(po)
		maxK := uint8(0)
		sumPayload := 0
		for p := range parts {
			n := blockSize >> uint(po)
			if p == 0 {
				n -= predOrder
			}
			pl := estimatePartitionPlan(sc.zzSum[p], sc.maxU[p], n)
			if !pl.escape && pl.param > maxK {
				maxK = pl.param
			}
			sumPayload += pl.payload
		}
		pb := 4
		if maxK > riceMaxParam4 {
			pb = 5
		}
		total := 2 + 4 + parts*pb + sumPayload
		if total <= bestTotal {
			bestTotal = total
			bestPO = po
		}
		if po > 0 {
			half := parts >> 1
			for p := range half {
				sc.zzSum[p] = sc.zzSum[2*p] + sc.zzSum[2*p+1]
				sc.maxU[p] = max(sc.maxU[2*p], sc.maxU[2*p+1])
			}
		}
	}
	return bestPO, bestTotal
}

// refineRiceOrder computes exact per-partition Rice parameters (checking a
// 4-parameter window [est-1..est+2] via SIMD plus escape) for a single partition
// order po, writing the plans into dst[:1<<po].
func refineRiceOrder(res []int32, blockSize, predOrder, po int, dst []partPlan) (paramBits, totalBits int) {
	parts := 1 << uint(po)
	partLen := blockSize >> uint(po)
	idx := 0
	maxK := uint8(0)
	sumPayload := 0

	for p := range parts {
		n := partLen
		if p == 0 {
			n -= predOrder
			if n < 0 {
				n = 0
			}
		}
		if n == 0 {
			dst[p] = partPlan{}
			continue
		}
		sub := res[idx : idx+n]
		idx += n

		zzSum, maxU := riceFinestStats(sub)
		est := 0
		if mean := zzSum / uint64(n); mean > 0 {
			est = bits.Len64(mean)
		}
		kLo := est - 2
		if kLo < 0 {
			kLo = 0
		}
		if kLo > riceMaxParam5-3 {
			kLo = riceMaxParam5 - 3
		}
		s0, s1, s2, s3 := riceExactShifts4(sub, kLo)
		sums := [4]uint64{s0, s1, s2, s3}

		bestK := kLo
		bestBits := int64(^uint64(0) >> 1)
		for d := range 4 {
			k := kLo + d
			b := int64(sums[d]) + int64(n)*int64(1+k)
			if b < bestBits {
				bestBits = b
				bestK = k
			}
		}

		pl := partPlan{param: uint8(bestK), payload: int(bestBits)}
		if raw := bits.Len64(maxU); raw <= riceMaxRawBits {
			escBits := 5 + raw*n
			if int64(escBits) < bestBits {
				pl = partPlan{escape: true, rawBits: uint8(raw), payload: escBits}
			}
		}
		dst[p] = pl
		if !pl.escape && pl.param > maxK {
			maxK = pl.param
		}
		sumPayload += pl.payload
	}

	paramBits = 4
	if maxK > riceMaxParam4 {
		paramBits = 5
	}
	totalBits = 2 + 4 + parts*paramBits + sumPayload
	return paramBits, totalBits
}

// refineRicePlan refines the chosen partition order (and for high compression
// levels also probes adjacent feasible orders po-1 and po+1) into sc.plans.
func refineRicePlan(res []int32, blockSize, predOrder, estPO, maxPartOrder int, probeNeighbors bool, sc *riceScratch) (bestPO int, plans []partPlan, paramBits, totalBits int) {
	pmax := feasiblePartitionOrder(blockSize, predOrder, maxPartOrder)
	if estPO > pmax {
		estPO = pmax
	}
	sc.ensure(1 << uint(pmax))

	pb, tot := refineRiceOrder(res, blockSize, predOrder, estPO, sc.plans[:1<<uint(estPO)])
	bestPO = estPO
	paramBits = pb
	totalBits = tot

	if probeNeighbors {
		for _, candPO := range [2]int{estPO - 1, estPO + 1} {
			if candPO < 0 || candPO > pmax {
				continue
			}
			cpb, ctot := refineRiceOrder(res, blockSize, predOrder, candPO, sc.cur[:1<<uint(candPO)])
			if ctot < totalBits || (ctot == totalBits && candPO < bestPO) {
				bestPO = candPO
				paramBits = cpb
				totalBits = ctot
				sc.plans = append(sc.plans[:0], sc.cur[:1<<uint(candPO)]...)
			}
		}
	}
	return bestPO, sc.plans[:1<<uint(bestPO)], paramBits, totalBits
}

// writeRicePlanned emits the Rice coding method, partition order, per-partition
// parameters, and residual payloads using the assembly-accelerated partition
// writer.
func writeRicePlanned(bw *bitWriter, res []int32, blockSize, predOrder int, plans []partPlan, paramBits int) {
	method := uint64(riceMethod4Bit)
	escapeCode := uint64(riceEscape4)
	if paramBits == 5 {
		method = riceMethod5Bit
		escapeCode = riceEscape5
	}
	po := bits.Len(uint(len(plans))) - 1
	bw.writeBits(method, 2)
	bw.writeBits(uint64(po), 4)

	partitions := 1 << uint(po)
	partLen := blockSize >> uint(po)
	idx := 0
	for p := range partitions {
		n := partLen
		if p == 0 {
			n -= predOrder
			if n < 0 {
				n = 0
			}
		}
		pl := plans[p]
		if pl.escape {
			bw.writeBits(escapeCode, uint(paramBits))
			bw.writeBits(uint64(pl.rawBits), 5)
			if pl.rawBits > 0 {
				raw := uint(pl.rawBits)
				for i := range n {
					bw.writeSignedBits(int64(res[idx+i]), raw)
				}
			}
		} else {
			bw.writeBits(uint64(pl.param), uint(paramBits))
			if n > 0 {
				// Reserve exact upper bound + 16 bytes slack so the assembly
				// writer never needs capacity checks inside the tight loop.
				needBytes := (pl.payload+int(bw.nbit)+63)/8 + 16
				bw.ensureExtra(needBytes)
				startLen := len(bw.buf)
				dst := bw.buf[startLen : startLen+needBytes]
				written, outAcc, outNbit := writeRicePartition(dst, res[idx:idx+n], uint(pl.param), bw.acc, bw.nbit)
				bw.buf = bw.buf[:startLen+written]
				bw.acc = outAcc
				bw.nbit = outNbit
			}
		}
		idx += n
	}
}
