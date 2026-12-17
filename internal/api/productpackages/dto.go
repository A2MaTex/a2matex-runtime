package productpackages

import (
	"encoding/json"

	packagevalidation "github.com/A2MaTex/a2matex-runtime/internal/validation/productpackage"
)

type InputSchemaRequest struct {
	PackageRef      string `json:"packageRef"`
	LauncherVersion string `json:"launcherVersion"`
}

type InputSchemaResponse struct {
	RequiredCapabilities []string                                  `json:"requiredCapabilities"`
	Requirements         *packagevalidation.InspectionRequirements `json:"requirements,omitempty"`
	Package              packagevalidation.PublicPackage           `json:"package"`
	InputSchema          json.RawMessage                           `json:"inputSchema"`
}
