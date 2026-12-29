package config

import (
	"bytes"
	"regexp"

	"github.com/eenchev/prometheus-universal-exporter/internal/model"
)

// A YAML document takes tens of times its size in memory while it is read.
// For tens of thousands of static targets, that is most of what an exporter
// ever takes, and with a memory limit the garbage collector then has it wait
// many seconds for its targets. So a large file is read a piece at a time:
// some targets, under the file's other keys.

// targetsPiece is the least a piece holds of the targets, in bytes. A file
// with less is read whole.
const targetsPiece = 512 << 10

// anchorRE finds what may be an anchor.
var anchorRE = regexp.MustCompile(`[\s,\[{:]&`)

// parseTargetsInPieces is parseStaticTargets for a large file whose last key
// is targets, a block sequence indented as the allocator writes it. It is nil
// for any other file, for one whose targets may have anchors, which another
// piece's aliases would miss, and for one with a mistake, which reading it
// whole then tells at its line. A split within a text makes such a mistake,
// as the piece before ends in an open text.
func parseTargetsInPieces(path string, b []byte) *model.StaticTargetFile {
	if len(b) < 2*targetsPiece {
		return nil
	}
	const key, item = "targets:\n", "\n  - "
	start := 0
	if !bytes.HasPrefix(b, []byte(key)) {
		if start = bytes.Index(b, []byte("\n"+key)) + 1; start == 0 {
			return nil
		}
	}
	start += len(key)
	head, targets := b[:start:start], b[start:]
	if !bytes.HasPrefix(targets, []byte(item[1:])) || anchorRE.Match(targets) {
		return nil
	}
	// A line that is not indented is another key's, or ends the document.
	for i := 0; i < len(targets); {
		next := bytes.IndexByte(targets[i:], '\n')
		if targets[i] != ' ' && targets[i] != '\n' {
			return nil
		}
		if next < 0 {
			break
		}
		i += next + 1
	}
	var whole *model.StaticTargetFile
	for len(targets) > 0 {
		end := len(targets)
		if end > targetsPiece {
			if next := bytes.Index(targets[targetsPiece:], []byte(item)); next >= 0 {
				end = targetsPiece + next + 1
			}
		}
		piece, err := parseStaticTargets(path, append(head, targets[:end]...))
		if err != nil || len(piece.Discovered) > 0 || len(piece.Observers) > 0 || piece.Rules != nil {
			return nil
		}
		if whole == nil {
			whole = piece
		} else {
			whole.Targets = append(whole.Targets, piece.Targets...)
		}
		targets = targets[end:]
	}
	whole.Written = len(whole.Targets)
	return whole
}
