package scrub

import (
	"github.com/sercanarga/pcileechgen/internal/board"
	"github.com/sercanarga/pcileechgen/internal/donor"
	"github.com/sercanarga/pcileechgen/internal/firmware/overlay"
	"github.com/sercanarga/pcileechgen/internal/pci"
)

// ScrubContext holds pre-parsed data shared across all pipeline passes.
type ScrubContext struct {
	Caps      []pci.Capability
	ExtCaps   []pci.ExtCapability
	ClassCode uint32
	Bar0Size  int
	BARSizes  [6]int // donor-declared BAR sizes in bytes (0 = unknown); BAR>=1 preserved when >0
	MSIXData  *donor.MSIXData
}

// ScrubPass is one step in the config space scrubbing pipeline.
// Each pass reads and/or modifies the config space via the overlay map.
type ScrubPass interface {
	Name() string
	Apply(cs *pci.ConfigSpace, b *board.Board, om *overlay.Map, ctx *ScrubContext)
}

// defaultPipeline returns the ordered list of scrub passes.
func defaultPipeline() []ScrubPass {
	return []ScrubPass{
		&clearMiscPass{},
		&fixSubsysPass{},
		&sanitizeCmdStatusPass{},
		&injectPCIeCapPass{},
		&scrubPCIeCapPass{},
		&scrubPMCapPass{},
		&scrubAERPass{},
		&normalizeAERMasksPass{},
		&filterExtCapsPass{},
		&clampBARsPass{},
		&injectMSIXCapPass{},
		&relocateMSIXPass{},
		&clampLinkPass{},
		&scrubASPMPass{},
		&clampDeviceCapPass{},
		&applyVendorQuirksPass{},
		&pruneStdCapsPass{},
		&zeroVendorPass{},
		&relocateExtCapsPass{}, // last ext space write, ctx.ExtCaps offsets are stale after it
		&validateCapChainPass{},
	}
}
