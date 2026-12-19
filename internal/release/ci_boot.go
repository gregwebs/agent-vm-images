package release

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

type CheckCIBootEvidenceArgs struct {
	SourceRoot     string
	OriginalAssets string
	EvidenceDir    string
	Version        string
	SourceSha      string
}

func CheckCIBootEvidence(ctx context.Context, args CheckCIBootEvidenceArgs) error {
	releasePath := filepath.Join(args.EvidenceDir, "release", "release.json")
	release, err := AuthenticateMetadata(ctx, filepath.Dir(releasePath), args.Version)
	if err != nil {
		return err
	}
	if release.SourceSha != args.SourceSha {
		return errors.New("staged metadata signed source mismatch")
	}
	return ValidateAMD64Evidence(release, releasePath, args.OriginalAssets,
		filepath.Join(args.EvidenceDir, "verification"))
}

func PrepareCIDaemon() error {
	path := "/etc/docker/daemon.json"
	object := map[string]any{}
	if data, err := os.ReadFile(path); err == nil {
		value, err := decodeJSON(data)
		if err != nil {
			return err
		}
		parsed, ok := value.(map[string]any)
		if !ok {
			return errors.New("daemon configuration must be a JSON object")
		}
		object = parsed
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	features := map[string]any{}
	if existing, present := object["features"]; present {
		parsed, ok := existing.(map[string]any)
		if !ok {
			return errors.New("daemon features must be a JSON object")
		}
		features = parsed
	}
	features["containerd-snapshotter"] = true
	object["features"] = features
	encoded := encodeJSONCompact(object)
	return os.WriteFile(path, encoded, 0o666)
}

func OpenKVM() error {
	descriptor, err := openDeviceRW("/dev/kvm")
	if err != nil {
		return err
	}
	return closeDescriptor(descriptor)
}
