package main

import (
	"strings"
	"testing"
)

func TestValidateTagRejectsNumeric(t *testing.T) {
	for _, ok := range []string{"", "news", "2024a"} {
		if err := validateTag(ok); err != nil {
			t.Errorf("validateTag(%q) = %v, want nil", ok, err)
		}
	}
	// "tech-2024" now rejected: dash → underscore on OPML import (B2).
	for _, bad := range []string{"2024", "5", "007", "tech-2024"} {
		if err := validateTag(bad); err == nil {
			t.Errorf("validateTag(%q) = nil, want error (numeric-only or would be mutated by import)", bad)
		}
	}
}

func TestValidatePipe(t *testing.T) {
	// default recipe: #default disallowed; unknown #-token disallowed; built-ins/shell ok.
	if err := validatePipe([]string{"#sanitize", "#minify", "jq ."}, false); err != nil {
		t.Errorf("valid default pipe rejected: %v", err)
	}
	if err := validatePipe([]string{"#default"}, false); err == nil {
		t.Error("default recipe accepted #default, want error")
	}
	if err := validatePipe([]string{"#sanitise"}, false); err == nil {
		t.Error("accepted typo'd #sanitise, want error")
	}
	// non-default recipe: #default allowed.
	if err := validatePipe([]string{"#readability", "#default"}, true); err != nil {
		t.Errorf("non-default recipe with #default rejected: %v", err)
	}
}

// validateTag gives its own messages (D218 B5): they used to wrap
// normalizeGroupName's, which tell an OPML importer to "use -g".
func TestValidateTagMessages(t *testing.T) {
	for _, tc := range []struct{ tag, want string }{
		{"news/", "empty"},
		{"/news", "empty"},
		{"news/123", "digits"},
		{"españa", "a–z, 0–9 and _"},
		{"News", "a–z, 0–9 and _"},
		{"my-blog", "a–z, 0–9 and _"},
	} {
		err := validateTag(tc.tag)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("validateTag(%q) = %v, want an error containing %q", tc.tag, err, tc.want)
			continue
		}
		for _, no := range []string{"-g", "OPML"} {
			if strings.Contains(err.Error(), no) {
				t.Errorf("validateTag(%q) = %q, must not mention %q", tc.tag, err, no)
			}
		}
	}
	if err := validateTag("news/tech_2"); err != nil {
		t.Errorf("validateTag(news/tech_2) = %v, want nil", err)
	}
}
