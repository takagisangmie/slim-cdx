package prompts

import _ "embed"

//go:embed base.tmpl
var Base string

//go:embed review.tmpl
var Review string
