// Package rankedstyle defines the artwork identity shared by the renderer and clients.
package rankedstyle

const (
	Inset   = "inset"
	Corner  = "corner"
	Caption = "caption"
	Edge    = "edge"
	Wide    = "wide"

	Portrait = Corner

	// RendererVersion versions the generated cache. Bump it when rank
	// rendering changes, including the landscape composite.
	RendererVersion = "1"
	Version         = Portrait + "-" + RendererVersion
	QueryParam      = "rs"
)
