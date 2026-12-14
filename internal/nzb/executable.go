package nzb

import "github.com/braedonsaunders/ether/internal/releaseparse"

// HasExecutablePayload reports whether any of the largest listed payloads is
// an executable or script. Listed segment sizes suffice without article reads.
func (n *NZB) HasExecutablePayload() bool {
	var largest int64
	var executable bool
	for _, f := range n.Files {
		if !f.Info.Kind.IsPayload() || f.Info.Kind == KindNFO || f.Info.Kind == KindSFV {
			continue
		}
		size := f.Bytes()
		if size < largest {
			continue
		}
		isExecutable := releaseparse.IsExecutableRelease(f.Name) ||
			(f.SubjectName != "" && f.SubjectName != f.Name && releaseparse.IsExecutableRelease(f.SubjectName))
		executable = isExecutable || size == largest && executable
		largest = size
	}
	return executable
}
