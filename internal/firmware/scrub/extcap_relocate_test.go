package scrub

import (
	"fmt"
	"testing"

	"github.com/sercanarga/pcileechgen/internal/pci"
)

const testDSNLo, testDSNHi = 0x44332211, 0x88776655

// hostReadExt mirrors what the host gets from a pcie_7x build with DSN on and AER off:
// the hard DSN answers 0x100-0x10B (next 0x10C), everything from 0x10C comes from the shadow COE.
func hostReadExt(shadow *pci.ConfigSpace, off int) uint32 {
	switch off {
	case 0x100:
		return makeExtCapHeader(pci.ExtCapIDDeviceSerialNumber, userExtCapStart)
	case 0x104:
		return testDSNLo
	case 0x108:
		return testDSNHi
	}
	return shadow.ReadU32(off)
}

// walkHostExtChain walks the ext chain the way the host does, erroring on a bad pointer or a revisit.
func walkHostExtChain(read func(int) uint32) (map[uint16]int, error) {
	found := map[uint16]int{}
	seen := map[int]bool{}
	for off := 0x100; off != 0; {
		if off < 0x100 || off&3 != 0 || off >= pci.ConfigSpaceSize {
			return found, fmt.Errorf("ext cap pointer 0x%03X out of range", off)
		}
		if seen[off] {
			return found, fmt.Errorf("ext cap chain loops back to 0x%03X", off)
		}
		seen[off] = true
		hdr := read(off)
		if hdr == 0 || hdr == 0xFFFFFFFF {
			break
		}
		found[uint16(hdr&0xFFFF)] = off
		off = int(hdr>>20) & 0xFFC
	}
	return found, nil
}

func dsnDonorConfigSpace() *pci.ConfigSpace {
	cs := pci.NewConfigSpace()
	cs.Size = pci.ConfigSpaceSize
	cs.WriteU16(0x00, 0x8086)
	cs.WriteU16(0x02, 0x1533)
	cs.WriteU16(0x06, 0x0010)

	// AER@0x100 -> DSN@0x140 -> LTR@0x150, like a typical intel nic
	cs.WriteU32(0x100, makeExtCapHeader(pci.ExtCapIDAER, 0x140))
	cs.WriteU32(0x13C, 0xA5A5A5A5) // last AER dword
	cs.WriteU32(0x140, makeExtCapHeader(pci.ExtCapIDDeviceSerialNumber, 0x150))
	cs.WriteU32(0x144, testDSNLo)
	cs.WriteU32(0x148, testDSNHi)
	cs.WriteU32(0x150, makeExtCapHeader(pci.ExtCapIDLTR, 0))
	cs.WriteU32(0x154, 0x10031003) // max snoop / no-snoop latency
	return cs
}

func TestRelocateExtCaps_ChainStartsAt0x10C(t *testing.T) {
	scrubbed := ScrubConfigSpace(dsnDonorConfigSpace(), nil)

	if got := scrubbed.ReadU32(0x100); got != makeExtCapHeader(pci.ExtCapIDDeviceSerialNumber, 0x10C) {
		t.Errorf("0x100 = %08X, want DSN header -> 0x10C", got)
	}
	if lo, hi := scrubbed.ReadU32(0x104), scrubbed.ReadU32(0x108); lo != testDSNLo || hi != testDSNHi {
		t.Errorf("DSN = %08X%08X, want donor serial", hi, lo)
	}
	if got := scrubbed.ReadU32(0x10C); got != makeExtCapHeader(pci.ExtCapIDAER, 0x14C) {
		t.Errorf("0x10C = %08X, want AER header -> 0x14C", got)
	}
	if got := scrubbed.ReadU32(0x10C + 0x3C); got != 0xA5A5A5A5 {
		t.Errorf("relocated AER body lost its last dword: %08X", got)
	}
	if got := scrubbed.ReadU32(0x14C); got != makeExtCapHeader(pci.ExtCapIDLTR, 0) {
		t.Errorf("0x14C = %08X, want LTR header, next 0", got)
	}
	if got := scrubbed.ReadU32(0x150); got != 0x10031003 {
		t.Errorf("relocated LTR body = %08X, want 10031003", got)
	}
	for off := 0x154; off < pci.ConfigSpaceSize; off += 4 {
		if v := scrubbed.ReadU32(off); v != 0 {
			t.Fatalf("stale donor bytes left at 0x%03X: %08X", off, v)
		}
	}

	found, err := walkHostExtChain(func(off int) uint32 { return hostReadExt(scrubbed, off) })
	if err != nil {
		t.Fatalf("host walk: %v", err)
	}
	for id, want := range map[uint16]int{
		pci.ExtCapIDDeviceSerialNumber: 0x100,
		pci.ExtCapIDAER:                0x10C,
		pci.ExtCapIDLTR:                0x14C,
	} {
		if found[id] != want {
			t.Errorf("host walk: %s at 0x%03X, want 0x%03X", pci.ExtCapabilityName(id), found[id], want)
		}
	}

	// the shadow image on its own walks the same chain (device model, variance)
	if parsed := pci.ParseExtCapabilities(scrubbed); len(parsed) != 3 {
		t.Errorf("ParseExtCapabilities on shadow found %d caps, want 3", len(parsed))
	}
}

// before the fix the donor AER sat at 0x100 under the hard DSN, so the host read
// AER+0x0C (uncorrectable severity) at 0x10C as an ext cap header
func TestRelocateExtCaps_HostWalkBeforeRelocationIsBroken(t *testing.T) {
	cs := dsnDonorConfigSpace()
	cs.WriteU32(0x10C, 0x0045E011) // what normalizeAERMasksPass writes at AER+0x0C
	found, err := walkHostExtChain(func(off int) uint32 { return hostReadExt(cs, off) })
	if _, ok := found[pci.ExtCapIDLTR]; ok || err == nil {
		t.Fatalf("expected the unrelocated chain to break behind the hard DSN, found %v err %v", found, err)
	}
}

func TestRelocateExtCaps_TerminalAERKeepsFullLength(t *testing.T) {
	cs := pci.NewConfigSpace()
	cs.Size = pci.ConfigSpaceSize
	cs.WriteU16(0x06, 0x0010)
	// DSN@0x100 -> LTR@0x200 -> AER@0x110 (backward, terminal)
	cs.WriteU32(0x100, makeExtCapHeader(pci.ExtCapIDDeviceSerialNumber, 0x200))
	cs.WriteU32(0x104, testDSNLo)
	cs.WriteU32(0x108, testDSNHi)
	cs.WriteU32(0x200, makeExtCapHeader(pci.ExtCapIDLTR, 0x110))
	cs.WriteU32(0x110, makeExtCapHeader(pci.ExtCapIDAER, 0))
	cs.WriteU32(0x110+0x44, 0x5A5A5A5A) // TLP prefix log, last AER dword

	scrubbed := ScrubConfigSpace(cs, nil)

	found, err := walkHostExtChain(func(off int) uint32 { return hostReadExt(scrubbed, off) })
	if err != nil {
		t.Fatalf("host walk: %v", err)
	}
	aer, ok := found[pci.ExtCapIDAER]
	if !ok {
		t.Fatal("AER missing from host walk")
	}
	if got := scrubbed.ReadU32(aer + 0x44); got != 0x5A5A5A5A {
		t.Errorf("terminal AER cut short: +0x44 = %08X", got)
	}
}

func TestRelocateExtCaps_NoDSNLeavesChain(t *testing.T) {
	cs := pci.NewConfigSpace()
	cs.Size = pci.ConfigSpaceSize
	cs.WriteU16(0x06, 0x0010)
	cs.WriteU32(0x100, makeExtCapHeader(pci.ExtCapIDAER, 0x150))
	cs.WriteU32(0x150, makeExtCapHeader(pci.ExtCapIDLTR, 0))

	scrubbed := ScrubConfigSpace(cs, nil)
	if got := scrubbed.ReadU32(0x100); got != makeExtCapHeader(pci.ExtCapIDAER, 0x150) {
		t.Errorf("0x100 = %08X, want donor AER untouched without a DSN", got)
	}
}
