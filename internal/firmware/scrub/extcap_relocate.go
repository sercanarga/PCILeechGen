package scrub

import (
	"fmt"
	"log/slog"

	"github.com/sercanarga/pcileechgen/internal/board"
	"github.com/sercanarga/pcileechgen/internal/firmware/overlay"
	"github.com/sercanarga/pcileechgen/internal/pci"
)

// pcie_7x serves its hard DSN at 0x100-0x10B with next = EXT_PCI_CFG_Space_Addr*4.
// every board ships EXT_PCI_CFG_Space_Addr=0x043, so the host reaches the shadow at 0x10C
const userExtCapStart = 0x10C

// size for a terminal or backward-pointing cap (next can not size it).
// AER is 0x48 with root port regs and the TLP prefix log, 0x20 would cut its header log
const extCapFallbackSize = 0x20

var extCapFallbackSizes = map[uint16]int{
	pci.ExtCapIDAER: 0x48,
}

// donorHasDSN uses the same check as firmware.ExtractDeviceIDs, which drives CONFIG.DSN_Enabled
func donorHasDSN(extCaps []pci.ExtCapability) (pci.ExtCapability, bool) {
	for _, c := range extCaps {
		if c.ID == pci.ExtCapIDDeviceSerialNumber && len(c.Data) >= 12 {
			return c, true
		}
	}
	return pci.ExtCapability{}, false
}

type relocateExtCapsPass struct{}

func (p *relocateExtCapsPass) Name() string { return "relocate ext caps behind hard DSN" }
func (p *relocateExtCapsPass) Apply(cs *pci.ConfigSpace, b *board.Board, om *overlay.Map, ctx *ScrubContext) {
	dsn, ok := donorHasDSN(ctx.ExtCaps)
	if !ok {
		// DSN_Enabled=false also turns EXT_PCI_CFG_Space off in the IP, nothing to relocate
		return
	}
	RelocateExtCapsBehindDSN(cs, om, dsn)
}

type extCapPlacement struct {
	entry  extCapEntry
	length int
	newOff int
}

// RelocateExtCapsBehindDSN lays the donor ext chain out from 0x10C, where the hard DSN
// next pointer lands. 0x100-0x10B gets a DSN header pointing at 0x10C so the shadow image
// walks the same way the host sees it (the IP answers those bytes, not the shadow).
func RelocateExtCapsBehindDSN(cs *pci.ConfigSpace, om *overlay.Map, dsn pci.ExtCapability) {
	if cs.Size < pci.ConfigSpaceSize {
		return
	}

	var src [pci.ConfigSpaceSize]byte
	copy(src[:], cs.Data[:pci.ConfigSpaceSize])

	var placements []extCapPlacement
	cursor := userExtCapStart
	for _, e := range parseExtCapChain(cs) {
		if e.id == pci.ExtCapIDDeviceSerialNumber {
			continue // served by the hard DSN
		}
		length := e.nextOffset - e.offset
		if e.nextOffset <= e.offset {
			length = extCapFallbackSize
			if s, ok := extCapFallbackSizes[e.id]; ok && s > length {
				length = s
			}
		}
		if e.offset+length > pci.ConfigSpaceSize {
			length = pci.ConfigSpaceSize - e.offset
		}
		if cursor+length > pci.ConfigSpaceSize {
			slog.Warn("ext cap does not fit after relocation, dropping",
				"name", pci.ExtCapabilityName(e.id), "offset", fmt.Sprintf("0x%03x", e.offset))
			break
		}
		placements = append(placements, extCapPlacement{entry: e, length: length, newOff: cursor})
		cursor += (length + 3) &^ 3
	}

	var dst [pci.ConfigSpaceSize]byte
	dsnHdr := uint32(pci.ExtCapIDDeviceSerialNumber) | uint32(dsn.Version&0xF)<<16 | uint32(userExtCapStart)<<20
	putU32(dst[:], 0x100, dsnHdr)
	copy(dst[0x104:0x10C], dsn.Data[4:12])

	for i, pl := range placements {
		copy(dst[pl.newOff:pl.newOff+pl.length], src[pl.entry.offset:pl.entry.offset+pl.length])
		next := 0
		if i+1 < len(placements) {
			next = placements[i+1].newOff
		}
		hdr := getU32(src[:], pl.entry.offset)
		putU32(dst[:], pl.newOff, (hdr&0x000FFFFF)|uint32(next)<<20)
	}

	for off := 0x100; off < pci.ConfigSpaceSize; off += 4 {
		om.WriteU32(off, getU32(dst[:], off), "relocate ext cap chain behind hard DSN (0x10C)")
	}
}

func getU32(b []byte, off int) uint32 {
	return uint32(b[off]) | uint32(b[off+1])<<8 | uint32(b[off+2])<<16 | uint32(b[off+3])<<24
}

func putU32(b []byte, off int, v uint32) {
	b[off] = byte(v)
	b[off+1] = byte(v >> 8)
	b[off+2] = byte(v >> 16)
	b[off+3] = byte(v >> 24)
}
