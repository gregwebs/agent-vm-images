package artifactpin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateTrustedRoot(t *testing.T) {
	valid := `{"mediaType":"application/vnd.dev.sigstore.trustedroot+json;version=0.1","certificateAuthorities":[{"subject":{"commonName":"fixture"}}]}`
	second := `{"mediaType":"application/vnd.dev.sigstore.trustedroot+json;version=0.1","timestampAuthorities":[{"subject":{"commonName":"fixture"}}]}`
	cases := []struct {
		label  string
		raw    string
		needle string
	}{
		{label: "empty", raw: " \n\t\n", needle: "trusted root is empty"},
		{label: "not json", raw: "not json\n", needle: "not valid JSON"},
		{label: "not an object", raw: "[]\n", needle: "not a JSON object"},
		{label: "wrong media type", raw: `{"mediaType":"application/other","certificateAuthorities":[{}]}` + "\n", needle: "trustedroot mediaType"},
		{label: "media type lookalike", raw: `{"mediaType":"application/vnd.dev.sigstore.trustedroot+jsonx","certificateAuthorities":[{}]}` + "\n", needle: "trustedroot mediaType"},
		{label: "no trust material", raw: `{"mediaType":"application/vnd.dev.sigstore.trustedroot+json;version=0.1","tlogs":[]}` + "\n", needle: "no trust material"},
		{label: "bad second line", raw: valid + "\n" + `{"mediaType":"application/other","certificateAuthorities":[{}]}` + "\n", needle: "trustedroot mediaType"},
	}
	for _, test := range cases {
		t.Run(test.label, func(t *testing.T) {
			err := ValidateTrustedRoot([]byte(test.raw), "gh")
			if err == nil || !IsRefusal(err) || !strings.Contains(err.Error(), test.needle) {
				t.Fatalf("refusal %v does not mention %q", err, test.needle)
			}
		})
	}
	if err := ValidateTrustedRoot([]byte(valid+"\r\n\n"+second+"\n"), "gh"); err != nil {
		t.Fatalf("refused a valid multi-line trusted root: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(repositoryRoot(t), "images", "artifacts", "gh-trusted-root.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateTrustedRoot(raw, "gh"); err != nil {
		t.Fatalf("refused the committed trusted root: %v", err)
	}
}
