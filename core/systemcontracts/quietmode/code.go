// Package quietmode embeds the BEP-745 controller runtime installed at Ptolemy.
package quietmode

import _ "embed"

//go:embed QuietModeController
var ControllerCode string
