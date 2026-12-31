// Package fallback preserves changes whose language or build context is unsupported.
package fallback

import "github.com/0xauditx/diffslate/internal/model"

const Tier = "file-level fallback"

func File(path string, edits []model.Edit) model.Cluster {
	return model.Cluster{Kind: "Standalone", AnalysisTier: Tier, Atoms: []model.Atom{{Path: path, Edits: edits}}}
}
