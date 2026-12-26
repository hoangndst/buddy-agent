package repomap

import (
	"math"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

const (
	defaultPPRIterations = 20
	defaultPPRDamping    = 0.85
)

// RankOptions configures Personalized PageRank over extracted repository files.
type RankOptions struct {
	FocusFiles []string
	Iterations int
	Damping    float64
}

// RankedFile pairs a FileInfo with its computed PageRank score.
type RankedFile struct {
	Path    string
	Score   float64
	Focused bool
	Info    *FileInfo
}

type defEntry struct {
	fileIdx  int
	exported bool
}

// RankFiles builds a directed symbol-reference graph across files and runs
// Personalized PageRank biasing teleport weight toward opts.FocusFiles.
func RankFiles(files []*FileInfo, opts RankOptions) []RankedFile {
	n := len(files)
	if n == 0 {
		return nil
	}

	iterations := opts.Iterations
	if iterations <= 0 {
		iterations = defaultPPRIterations
	}
	damping := opts.Damping
	if damping <= 0 || damping >= 1 {
		damping = defaultPPRDamping
	}

	focusSet := normalizeFocusSet(opts.FocusFiles)

	// Index symbol definitions: symbol name -> list of defining files.
	defs := make(map[string][]defEntry)
	for i, f := range files {
		seenInFile := make(map[string]bool)
		for _, sym := range f.Symbols {
			if len(sym.Name) < 2 || seenInFile[sym.Name] {
				continue
			}
			seenInFile[sym.Name] = true
			defs[sym.Name] = append(defs[sym.Name], defEntry{
				fileIdx:  i,
				exported: sym.Exported,
			})
		}
	}

	// Build directed weighted adjacency list: srcFile -> dstFile -> weight.
	// If srcFile references a symbol defined in dstFile, add edge src -> dst.
	adj := make([]map[int]float64, n)
	outWeight := make([]float64, n)
	for i, f := range files {
		srcFocused := focusSet[normalizeRelPath(f.Path)]
		srcMul := 1.0
		if srcFocused {
			srcMul = 5.0
		}
		for ident, count := range f.Refs {
			definers := defs[ident]
			if len(definers) == 0 || (n > 25 && len(definers) > 20) {
				continue
			}
			base := math.Sqrt(float64(count)) / float64(len(definers))
			for _, d := range definers {
				if d.fileIdx == i {
					continue
				}
				w := base * srcMul
				if d.exported {
					w *= 1.5
				}
				if adj[i] == nil {
					adj[i] = make(map[int]float64)
				}
				adj[i][d.fileIdx] += w
				outWeight[i] += w
			}
		}
	}

	// Personalized teleport vector.
	teleport := make([]float64, n)
	focusCount := 0
	for _, f := range files {
		if focusSet[normalizeRelPath(f.Path)] {
			focusCount++
		}
	}
	if focusCount > 0 {
		// Heavily bias teleport probability toward focus files (90% focus, 10% uniform)
		// so both focus files and files connected to them dominate without collapsing
		// unrelated subgraphs to zero.
		focusShare := 0.9 / float64(focusCount)
		uniformShare := 0.1 / float64(n)
		for i, f := range files {
			teleport[i] = uniformShare
			if focusSet[normalizeRelPath(f.Path)] {
				teleport[i] += focusShare
			}
		}
	} else {
		uniform := 1.0 / float64(n)
		for i := range teleport {
			teleport[i] = uniform
		}
	}

	rank := make([]float64, n)
	copy(rank, teleport)
	next := make([]float64, n)

	for iter := 0; iter < iterations; iter++ {
		for i := range next {
			next[i] = (1.0 - damping) * teleport[i]
		}
		dangling := 0.0
		for i := 0; i < n; i++ {
			if outWeight[i] == 0 {
				dangling += rank[i]
				continue
			}
			factor := damping * rank[i] / outWeight[i]
			for j, w := range adj[i] {
				next[j] += factor * w
			}
		}
		if dangling > 0 {
			df := damping * dangling
			for i := 0; i < n; i++ {
				next[i] += df * teleport[i]
			}
		}
		rank, next = next, rank
	}

	ranked := make([]RankedFile, n)
	for i, f := range files {
		p := normalizeRelPath(f.Path)
		ranked[i] = RankedFile{
			Path:    p,
			Score:   rank[i],
			Focused: focusSet[p],
			Info:    f,
		}
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].Path < ranked[j].Path
	})
	return ranked
}

func normalizeFocusSet(focusFiles []string) map[string]bool {
	set := make(map[string]bool, len(focusFiles))
	for _, f := range focusFiles {
		clean := normalizeRelPath(f)
		if clean != "" && clean != "." {
			set[clean] = true
		}
	}
	return set
}

func normalizeRelPath(p string) string {
	s := filepath.ToSlash(strings.TrimSpace(p))
	if s == "" {
		return ""
	}
	s = strings.TrimPrefix(s, "./")
	s = path.Clean(s)
	return strings.TrimPrefix(s, "./")
}
