package scrapeconfig

import (
	"strings"
	"testing"
)

func TestValidateNameTemplateLengthCap(t *testing.T) {
	exact := strings.Repeat("a", maxNameTemplateBytes)
	if err := validateNameTemplate("folder_name_template", exact); err != nil {
		t.Fatalf("exact limit template unexpectedly failed: %v", err)
	}
	over := strings.Repeat("a", maxNameTemplateBytes+1)
	if err := validateNameTemplate("folder_name_template", over); err == nil {
		t.Fatal("oversized template unexpectedly passed validation")
	}
}
