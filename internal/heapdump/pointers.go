package heapdump

import (
	"encoding/binary"
	"fmt"
	"math"

	"github.com/NuperSu/bubblepprof/internal/heapsnapshot"
)

// extractPointers decodes pointer values out of a contiguous memory range
// using the field list emitted by the runtime.
//
// `slotAddrs`, if non-nil, will be appended with (containerAddr + offset)
// for every non-zero pointer target decoded (used for global root attribution).
// `targets`, if non-nil, will be appended with the decoded pointer values
// (zero values are skipped).
//
// For FieldKindIface and FieldKindEface, only the data word (second word) is
// emitted; the type/itab word (first word) is scalar in the GC bitmap and is
// not a graph edge. The data word is a candidate heap pointer: the graph
// resolver drops any value that does not map to a known heap object, so
// static-storage and stack-storage interface values produce no false edges.
//
// Out-of-bounds offsets and unsupported field kinds become warnings
// appended via warn rather than fatal errors so the rest of the dump can
// still be parsed.
//
// Returns the number of iface and eface fields processed. Callers fold
// these counts into ParseStats for diagnostic output.
func extractPointers(
	contents []byte,
	fields []heapsnapshot.Field,
	ptrSize int,
	byteOrder binary.ByteOrder,
	containerAddr uint64,
	context string,
	targets *[]uint64,
	slots *[]uint64,
	warn func(string),
) (ifaceDecoded, efaceDecoded int) {
	ifaceDecoded, efaceDecoded, _ = extractPointersFrom(uint64(len(contents)), func(offset uint64) (uint64, bool, error) {
		ptr, ok := readPointer(contents, offset, ptrSize, byteOrder)
		return ptr, ok, nil
	}, fields, ptrSize, containerAddr, context, targets, slots, warn)
	return ifaceDecoded, efaceDecoded
}

func extractPointersFrom(size uint64, read func(uint64) (uint64, bool, error), fields []heapsnapshot.Field, ptrSize int, containerAddr uint64, context string, targets, slots *[]uint64, warn func(string)) (ifaceDecoded, efaceDecoded int, err error) {
	if ptrSize != 4 && ptrSize != 8 {
		if warn != nil {
			warn(fmt.Sprintf("%s: unsupported ptr size %d", context, ptrSize))
		}
		return 0, 0, nil
	}

	record := func(ptr, offset uint64) {
		if slots != nil {
			if offset > math.MaxUint64-containerAddr {
				if warn != nil {
					warn(fmt.Sprintf("%s: pointer slot address overflows uint64", context))
				}
				return
			}
			*slots = append(*slots, containerAddr+offset)
		}
		if targets != nil {
			*targets = append(*targets, ptr)
		}
	}
	for _, f := range fields {
		switch f.Kind {
		case heapsnapshot.FieldKindPtr:
			ptr, ok, err := read(f.Offset)
			if err != nil {
				return ifaceDecoded, efaceDecoded, err
			}
			if !ok {
				if warn != nil {
					warn(fmt.Sprintf("%s: pointer field offset %d out of bounds for size %d", context, f.Offset, size))
				}
				continue
			}
			if ptr != 0 {
				record(ptr, f.Offset)
			}
		case heapsnapshot.FieldKindIface, heapsnapshot.FieldKindEface:
			if f.Kind == heapsnapshot.FieldKindIface {
				ifaceDecoded++
			} else {
				efaceDecoded++
			}
			if f.Offset > math.MaxUint64-uint64(ptrSize) {
				if warn != nil {
					warn(fmt.Sprintf("%s: iface/eface data word offset overflows uint64", context))
				}
				continue
			}
			dataWord, ok, err := read(f.Offset + uint64(ptrSize))
			if err != nil {
				return ifaceDecoded, efaceDecoded, err
			}
			if !ok {
				if warn != nil {
					warn(fmt.Sprintf("%s: iface/eface data word at offset %d out of bounds for size %d",
						context, f.Offset+uint64(ptrSize), size))
				}
				continue
			}
			if dataWord != 0 {
				record(dataWord, f.Offset+uint64(ptrSize))
			}
		default:
			if warn != nil {
				warn(fmt.Sprintf("%s: unknown field kind %d at offset %d", context, f.Kind, f.Offset))
			}
		}
	}
	return ifaceDecoded, efaceDecoded, nil
}

func readPointer(contents []byte, offset uint64, ptrSize int, byteOrder binary.ByteOrder) (uint64, bool) {
	size := uint64(len(contents))
	if offset > size {
		return 0, false
	}
	if uint64(ptrSize) > size-offset {
		return 0, false
	}
	end := offset + uint64(ptrSize)
	slot := contents[offset:end]
	switch ptrSize {
	case 4:
		return uint64(byteOrder.Uint32(slot)), true
	case 8:
		return byteOrder.Uint64(slot), true
	}
	return 0, false
}
