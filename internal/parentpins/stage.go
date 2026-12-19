package parentpins

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func admissionState(root string) (string, error) {
	inventory := false
	if _, err := os.Lstat(filepath.Join(root, Inventory)); err == nil {
		inventory = true
	}
	present := 0
	for _, name := range PolicyFiles {
		if _, err := os.Lstat(filepath.Join(root, name)); err == nil {
			present++
		}
	}
	if !inventory && present == 0 {
		return "bootstrap", nil
	}
	if inventory && present == len(PolicyFiles) {
		return "existing", nil
	}
	return "", refusal("partial adoption; restore or recover before refreshing")
}

func requireState(request Request, root string) (*ParentInventory, error) {
	state, err := admissionState(root)
	if err != nil {
		return nil, err
	}
	if request.Bootstrap {
		if state != "bootstrap" {
			return nil, refusal("--bootstrap is only valid before the inventory is adopted")
		}
		return nil, nil
	}
	if state != "existing" {
		return nil, refusal("there is no inventory to refresh; run --bootstrap first")
	}
	raw, err := os.ReadFile(filepath.Join(root, Inventory))
	if err != nil {
		return nil, err
	}
	return parseInventoryBytes(raw)
}

func destinationPaths(request Request, root string, inventory *ParentInventory) ([]string, error) {
	paths := map[string]bool{Inventory: true}
	var recipes map[string][]ParentSpec
	if inventory != nil {
		recipes = inventory.Recipes
	} else {
		derived, err := deriveRecipes(root)
		if err != nil {
			return nil, err
		}
		recipes = derived
	}
	inPins := func(name string) bool {
		for _, pin := range request.Pins {
			if pin == name {
				return true
			}
		}
		return false
	}
	for path, specs := range recipes {
		for _, spec := range specs {
			if spec.Binding == "pin" && inPins(spec.Pin) {
				paths[path] = true
				break
			}
		}
	}
	if inPins(ReleasePin) {
		paths[LayersReadme] = true
	}
	if inPins(DebianPin) {
		for _, policy := range PolicyFiles {
			paths[policy] = true
		}
	}
	local := false
	for _, pin := range LocalPins {
		if inPins(pin) {
			local = true
		}
	}
	if local {
		paths[BaseManifest] = true
		paths[Extension] = true
	}
	result := make([]string, 0, len(paths))
	for path := range paths {
		result = append(result, path)
	}
	sort.Strings(result)
	return result, nil
}

func mergePins(existing map[string]Pin, resolved map[string]Pin) map[string]Pin {
	pins := map[string]Pin{}
	for name, pin := range existing {
		pins[name] = pin
	}
	for name, pin := range resolved {
		previous, had := pins[name]
		if had {
			if pin.Official != nil && previous.Official != nil {
				resolvedOn := previous.Official.ResolvedOn
				if pin.Official.Reference.Digest != previous.Official.Reference.Digest {
					resolvedOn = pin.Official.ResolvedOn
				}
				updated := *pin.Official
				updated.Verification = previous.Official.Verification
				updated.ResolvedOn = resolvedOn
				pin = Pin{Official: &updated}
			} else if pin.Release != nil && previous.Release != nil &&
				pin.Release.Reference.Digest == previous.Release.Reference.Digest &&
				pin.Release.Version == previous.Release.Version {
				updated := *pin.Release
				updated.Verification = previous.Release.Verification
				updated.ResolvedOn = previous.Release.ResolvedOn
				pin = Pin{Release: &updated}
			}
		}
		pins[name] = pin
	}
	return pins
}

func replaceLine(text, oldLine, newLine, path string) (string, error) {
	lines := splitLinesKeepEnds(text)
	hits := []int{}
	for index, line := range lines {
		if strings.TrimSpace(line) == oldLine {
			hits = append(hits, index)
		}
	}
	if len(hits) != 1 {
		return "", refusal("%s: expected exactly one '%s', found %d", path, oldLine, len(hits))
	}
	ending := ""
	if strings.HasSuffix(lines[hits[0]], "\n") {
		ending = "\n"
	}
	lines[hits[0]] = newLine + ending
	return strings.Join(lines, ""), nil
}

func splitLinesKeepEnds(text string) []string {
	lines := []string{}
	start := 0
	for index := 0; index < len(text); index++ {
		if text[index] == '\n' {
			lines = append(lines, text[start:index+1])
			start = index + 1
		}
	}
	if start < len(text) {
		lines = append(lines, text[start:])
	}
	return lines
}

func replaceToken(text, token, replacement, path string) (string, error) {
	count := strings.Count(text, token)
	if count != 1 {
		return "", refusal("%s: expected one occurrence of %s, found %d", path, token, count)
	}
	return strings.ReplaceAll(text, token, replacement), nil
}

func rewriteFromReference(text, oldReference, newReference, path string) (string, error) {
	froms, err := parentFroms(text)
	if err != nil {
		return "", err
	}
	for _, instruction := range froms {
		if instruction.ResolvedImage != oldReference {
			continue
		}
		if strings.Contains(instruction.RawImage, "$") {
			match := argReference.FindStringSubmatch(instruction.RawImage)
			if match == nil {
				return "", refusal("%s: unsupported FROM expansion %s", path, instruction.RawImage)
			}
			name := match[1]
			defaults := globalArgs(logicalInstructions(text))
			return replaceLine(text, "ARG "+name+"="+defaults[name], "ARG "+name+"="+newReference, path)
		}
		return replaceToken(text, instruction.RawImage, newReference, path)
	}
	return "", refusal("%s: no FROM instruction addresses %s", path, oldReference)
}

func currentReference(text, name string) (string, error) {
	froms, err := parentFroms(text)
	if err != nil {
		return "", err
	}
	for _, instruction := range froms {
		if pinForImage(instruction.ResolvedImage) == name {
			return instruction.ResolvedImage, nil
		}
	}
	return "", refusal("no FROM instruction addresses the %s parent", name)
}

func rewriteRecipes(inventory *ParentInventory, pins map[string]Pin, request Request, root string) (map[string][]byte, error) {
	staged := map[string][]byte{}
	var recipes map[string][]ParentSpec
	if inventory != nil {
		recipes = inventory.Recipes
	} else {
		derived, err := deriveRecipes(root)
		if err != nil {
			return nil, err
		}
		recipes = derived
	}
	paths := make([]string, 0, len(recipes))
	for path := range recipes {
		paths = append(paths, path)
	}
	sort.Strings(paths)
	for _, path := range paths {
		specs := recipes[path]
		bound := []string{}
		for _, spec := range specs {
			if spec.Binding != "pin" {
				continue
			}
			for _, pin := range request.Pins {
				if pin == spec.Pin {
					bound = append(bound, spec.Pin)
					break
				}
			}
		}
		if len(bound) == 0 {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(path)))
		if err != nil {
			return nil, err
		}
		text := string(raw)
		for _, name := range bound {
			var oldReference string
			if inventory != nil {
				oldReference = inventory.Pins[name].Reference().Text()
			} else {
				oldReference, err = currentReference(text, name)
				if err != nil {
					return nil, err
				}
			}
			newReference := pins[name].Reference().Text()
			if oldReference == newReference {
				continue
			}
			if name == ReleasePin {
				if strings.Count(text, oldReference) < 1 {
					return nil, refusal("%s: cannot locate the pinned reference %s", path, oldReference)
				}
				text = strings.ReplaceAll(text, oldReference, newReference)
			} else {
				text, err = rewriteFromReference(text, oldReference, newReference, path)
				if err != nil {
					return nil, err
				}
			}
		}
		staged[path] = []byte(text)
	}
	return staged, nil
}

// Stage resolves, authenticates and stages the selected pins into out.
func Stage(request Request, root, out string, resolvedOn Date) ([]string, error) {
	if _, err := os.Lstat(out); err == nil {
		return nil, refusal("refusing an existing staging directory: %s", out)
	}
	inventory, err := requireState(request, root)
	if err != nil {
		return nil, err
	}
	resolved := map[string]Pin{}
	notes := []string{}
	inPins := func(name string) bool {
		for _, pin := range request.Pins {
			if pin == name {
				return true
			}
		}
		return false
	}
	if inPins(DebianPin) {
		pin, note, err := resolveOfficial(OfficialPolicy{Name: DebianPin, Tag: DebianTag, ExpectedSource: DebianSource, RevisionFragment: false}, resolvedOn)
		if err != nil {
			return nil, err
		}
		resolved[DebianPin] = pin
		notes = append(notes, DebianPin+": "+note)
	}
	if inPins(GoPin) {
		tag, err := goTagDefault(root)
		if err != nil {
			return nil, err
		}
		pin, note, err := resolveOfficial(OfficialPolicy{Name: GoPin, Tag: tag, ExpectedSource: GoSource, RevisionFragment: true}, resolvedOn)
		if err != nil {
			return nil, err
		}
		resolved[GoPin] = pin
		notes = append(notes, GoPin+": "+note)
	}
	if inPins(ReleasePin) {
		var expected *Digest
		if request.Bootstrap {
			digest := Digest(StandardBootstrapDigest)
			expected = &digest
		} else if inventory != nil && inventory.Pins[ReleasePin].Release != nil &&
			inventory.Pins[ReleasePin].Release.Version == request.Version {
			digest := inventory.Pins[ReleasePin].Reference().Digest
			expected = &digest
		}
		scratch := filepath.Join(filepath.Dir(out), filepath.Base(out)+".release")
		if _, err := os.Lstat(scratch); err == nil {
			return nil, refusal("refusing an existing release scratch directory: %s", scratch)
		}
		pin, note, err := resolveRelease(root, request.Version, scratch, expected, StandardRepo, resolvedOn)
		if err != nil {
			return nil, err
		}
		resolved[ReleasePin] = pin
		notes = append(notes, ReleasePin+": "+note)
	}
	existingPins := map[string]Pin{}
	if inventory != nil {
		existingPins = inventory.Pins
	}
	pins := mergePins(existingPins, resolved)
	var recipes map[string][]ParentSpec
	if inventory != nil {
		recipes = inventory.Recipes
	} else {
		derived, err := deriveRecipes(root)
		if err != nil {
			return nil, err
		}
		recipes = derived
	}
	staged := map[string][]byte{Inventory: inventoryText(pins, recipes)}
	recipeBytes, err := rewriteRecipes(inventory, pins, request, root)
	if err != nil {
		return nil, err
	}
	for path, raw := range recipeBytes {
		staged[path] = raw
	}
	if inPins(ReleasePin) {
		raw, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(LayersReadme)))
		if err != nil {
			return nil, err
		}
		text := string(raw)
		oldReference := ""
		if inventory != nil {
			oldReference = inventory.Pins[ReleasePin].Reference().Text()
		} else {
			oldReference = StandardRepo + "@" + StandardBootstrapDigest
		}
		newReference := pins[ReleasePin].Reference().Text()
		if strings.Count(text, oldReference) < 1 && oldReference != newReference {
			return nil, refusal("%s: no reference to %s", LayersReadme, oldReference)
		}
		staged[LayersReadme] = []byte(strings.ReplaceAll(text, oldReference, newReference))
	}
	if inPins(DebianPin) {
		aptScratch := filepath.Join(filepath.Dir(out), filepath.Base(out)+".apt")
		if _, err := os.Lstat(aptScratch); err == nil {
			return nil, refusal("refusing an existing apt scratch directory: %s", aptScratch)
		}
		apt, err := extractAptPolicy(root, resolved[DebianPin].Official, aptScratch)
		if err != nil {
			return nil, err
		}
		for path, raw := range apt {
			staged[path] = raw
		}
	}
	local := false
	for _, pin := range LocalPins {
		if inPins(pin) {
			local = true
		}
	}
	if local {
		identityFiles, err := baseInputIdentity(root, staged, out)
		if err != nil {
			return nil, err
		}
		for path, raw := range identityFiles {
			staged[path] = raw
		}
	}
	candidates, err := walkRecipes(root)
	if err != nil {
		return nil, err
	}
	for path, raw := range staged {
		if _, exists := candidates[path]; exists {
			candidates[path] = string(raw)
		}
	}
	if _, err := stagedInventory(string(staged[Inventory]), candidates); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	destinations := make([]string, 0, len(staged))
	for path := range staged {
		destinations = append(destinations, path)
	}
	sort.Strings(destinations)
	for _, relative := range destinations {
		target := filepath.Join(out, "staged", filepath.FromSlash(relative))
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return nil, err
		}
		if err := os.WriteFile(target, staged[relative], 0o644); err != nil {
			return nil, err
		}
	}
	destinationsRaw, _ := json.Marshal(destinations)
	if err := os.WriteFile(filepath.Join(out, "destinations.json"), append(destinationsRaw, '\n'), 0o644); err != nil {
		return nil, err
	}
	summaryText := summary(request, root, inventory, pins, notes, destinations, staged)
	if err := os.WriteFile(filepath.Join(out, "summary.txt"), []byte(summaryText), 0o644); err != nil {
		return nil, err
	}
	return destinations, nil
}

func summary(request Request, root string, inventory *ParentInventory, pins map[string]Pin,
	notes []string, destinations []string, staged map[string][]byte) string {
	lines := []string{fmt.Sprintf("parent-pins: proposal (%s)", request.Label())}
	for _, name := range Pins {
		pin := pins[name]
		if inventory != nil {
			lines = append(lines, fmt.Sprintf("before %s: %s", name, inventory.Pins[name].Reference().Text()))
		}
		lines = append(lines, fmt.Sprintf("after  %s: %s", name, pin.Reference().Text()))
		if pin.Official != nil {
			official := pin.Official
			lines = append(lines, "  expected source: "+official.ExpectedSource)
			for _, platform := range OfficialPlatforms {
				record := official.Platforms[platform]
				lines = append(lines, fmt.Sprintf("  %s: %s revision %s created %s", platform, record.Manifest, record.Revision, record.Created))
				lines = append(lines, fmt.Sprintf("  %s source: %s", platform, record.Source))
			}
			lines = append(lines, fmt.Sprintf("  verification hash-only reviewed_on %s resolved_on %s", official.Verification.ReviewedOn, official.ResolvedOn))
			lines = append(lines, "  reason: "+official.Verification.Reason)
			lines = append(lines, "  evidence: "+strings.Join(official.Verification.Evidence, " "))
			lines = append(lines, "  reassess: "+official.Verification.Reassess)
		} else {
			release := pin.Release
			lines = append(lines, fmt.Sprintf("  version %s resolved_on %s", release.Version, release.ResolvedOn))
			for _, platform := range ReleasePlatforms {
				lines = append(lines, fmt.Sprintf("  %s: %s", platform, release.Platforms[platform].Manifest))
			}
			verification := release.Verification
			lines = append(lines, fmt.Sprintf("  verification github-attestation repository %s", verification.Repository))
			lines = append(lines, fmt.Sprintf("  signer workflow %s source ref %s", verification.SignerWorkflow, verification.SourceRef))
			lines = append(lines, fmt.Sprintf("  source sha %s release.json %s", verification.SourceSHA, verification.ReleaseJSONSHA256))
			lines = append(lines, "  invocation "+verification.InvocationURL)
		}
	}
	if request.Bootstrap {
		lines = append(lines, "proposal: every reviewed hash-only exception above is proposed for review; set reviewed_on to the actual review date before merging")
	}
	for _, name := range request.Pins {
		if inventory != nil && inventory.Pins[name].Reference().Digest != pins[name].Reference().Digest {
			if pins[name].Official != nil {
				lines = append(lines, fmt.Sprintf("hash-only exception requires renewed review: %s %s (reviewed_on %s; set it to the review date)", name, pins[name].Reference().Digest, pins[name].Official.Verification.ReviewedOn))
			}
		}
	}
	lines = append(lines, notes...)
	lines = append(lines, "apt open gaps: none; #96 removed both recorded third-party instructions and the record is closed")
	if raw, ok := staged[BaseManifest]; ok {
		identity := "sha256:" + fmt.Sprintf("%x", hashSHA256(raw))
		state := "changed"
		if committed, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(BaseManifest))); err == nil && bytes.Equal(committed, raw) {
			state = "unchanged"
		}
		lines = append(lines, fmt.Sprintf("base identity %s (%s; %s default follows it)", identity, state, Extension))
	}
	for _, relative := range PolicyFiles {
		current, ok := staged[relative]
		if !ok {
			continue
		}
		previous, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(relative)))
		if err != nil {
			lines = append(lines, fmt.Sprintf("apt policy %s: new file", relative))
		} else if bytes.Equal(previous, current) {
			lines = append(lines, fmt.Sprintf("apt policy %s: unchanged", relative))
		} else {
			lines = append(lines, fmt.Sprintf("apt policy %s: changed", relative))
			for _, line := range unifiedDiffLines("committed/"+relative, "proposed/"+relative, string(previous), string(current)) {
				lines = append(lines, "  "+line)
			}
		}
	}
	lines = append(lines, "destinations:")
	for _, path := range destinations {
		lines = append(lines, "  "+path)
	}
	return strings.Join(lines, "\n") + "\n"
}

func unifiedDiffLines(oldLabel, newLabel, oldText, newText string) []string {
	oldLines := splitDiffLines(oldText)
	newLines := splitDiffLines(newText)
	prefix := 0
	for prefix < len(oldLines) && prefix < len(newLines) && oldLines[prefix] == newLines[prefix] {
		prefix++
	}
	suffix := 0
	for suffix < len(oldLines)-prefix && suffix < len(newLines)-prefix &&
		oldLines[len(oldLines)-1-suffix] == newLines[len(newLines)-1-suffix] {
		suffix++
	}
	result := []string{"--- " + oldLabel, "+++ " + newLabel}
	result = append(result, oldLines[:prefix]...)
	for _, line := range oldLines[prefix : len(oldLines)-suffix] {
		result = append(result, "-"+line)
	}
	for _, line := range newLines[prefix : len(newLines)-suffix] {
		result = append(result, "+"+line)
	}
	result = append(result, oldLines[len(oldLines)-suffix:]...)
	return result
}

func splitDiffLines(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(strings.TrimSuffix(text, "\n"), "\n")
}
