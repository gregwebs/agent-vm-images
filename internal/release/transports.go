package release

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

type Controls struct {
	Scratch        string
	Arch           Arch
	Msb            string
	Prefix         string
	NetworkCreated bool
	Network        string
	Containers     []string
	Images         []string
	Sequence       int
	Env            map[string]string
	Pins           map[string]any
	Tool           string
	Registries     map[string]string
	Logs           []string
	StateDirs      []string
	Sampler        *Sampler
	Sampling       bool
	Graph          ImageGraph
}

func NewControls(ctx context.Context, scratch string, arch Arch, msb string) (*Controls, error) {
	base := filepath.Base(scratch)
	prefix := "avm264-" + strings.ReplaceAll(strings.ToLower(base), "_", "x")
	contextRaw, err := Run(ctx, []string{"docker", "context", "inspect"}, RunOptions{})
	if err != nil {
		return nil, err
	}
	contextValue, err := decodeJSON(contextRaw)
	if err != nil {
		return nil, err
	}
	endpoint, err := DockerEndpoint(contextValue)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(endpoint, "unix://") {
		return nil, errors.New("fixture controls require actual Unix Docker endpoint")
	}
	env := withEnv(environMap(), nil, "GITHUB_TOKEN", "GH_TOKEN", "PUBLISH_TOKEN",
		"GHCR_PACKAGE_INVENTORY_TOKEN", "REGISTRY_AUTH_FILE", "DOCKER_CONTEXT")
	auth := filepath.Join(scratch, "auth")
	if err := os.Mkdir(auth, 0o777); err != nil {
		return nil, err
	}
	pluginsRaw, err := Run(ctx, []string{"docker", "info", "--format", "{{json .ClientInfo.Plugins}}"}, RunOptions{})
	if err != nil {
		return nil, err
	}
	pluginsValue, err := decodeJSON(pluginsRaw)
	if err != nil {
		return nil, err
	}
	pluginPath, err := BuildxPlugin(pluginsValue)
	if err != nil {
		return nil, err
	}
	config := map[string]any{"auths": map[string]any{},
		"cliPluginsExtraDirs": []any{filepath.Dir(pluginPath)}}
	configBytes, _ := json.Marshal(config)
	configPath := filepath.Join(auth, "config.json")
	if err := os.WriteFile(configPath, append(configBytes, '\n'), 0o666); err != nil {
		return nil, err
	}
	env["DOCKER_HOST"] = endpoint
	env["DOCKER_CONFIG"] = auth
	env["REGISTRY_AUTH_FILE"] = configPath
	pins, err := readJSON(filepath.Join(Root, "script", "release", "tool-pins.json"))
	if err != nil {
		return nil, err
	}
	return &Controls{
		Scratch:    scratch,
		Arch:       arch,
		Msb:        msb,
		Prefix:     prefix,
		Network:    prefix + "-net",
		Env:        env,
		Pins:       pins,
		Registries: make(map[string]string),
		Sampler:    NewSampler(filepath.Join(scratch, "peak-samples.json"), []string{scratch}, nil),
	}, nil
}

func (c *Controls) Command(ctx context.Context, argv []string, expectedFailure bool, env map[string]string) ([]byte, error) {
	c.Sequence++
	name := fmt.Sprintf("command-%03d.log", c.Sequence)
	path := filepath.Join(c.Scratch, name)
	c.Logs = append(c.Logs, name)
	if env == nil {
		env = c.Env
	}
	return CaptureCommand(ctx, argv, path, envSlice(env), 1800*time.Second, expectedFailure, true)
}

func (c *Controls) StartRegistry(ctx context.Context, private bool) (string, string, error) {
	name := c.Prefix + "-public"
	if private {
		name = c.Prefix + "-private"
	}
	argv := []string{"docker", "create", "--name", name, "--network", c.Network, "-p", "127.0.0.1::5000"}
	if private {
		if _, err := exec.LookPath("htpasswd"); err != nil {
			return "", "", errors.New("fixture htpasswd prerequisite missing (apache2-utils on CI)")
		}
		password, err := c.Command(ctx, []string{"htpasswd", "-Bbn", "fixture", "fixture-password"}, false, nil)
		if err != nil {
			return "", "", err
		}
		folder := filepath.Join(c.Scratch, "private-auth")
		if err := os.Mkdir(folder, 0o777); err != nil {
			return "", "", err
		}
		if err := os.WriteFile(filepath.Join(folder, "htpasswd"), password, 0o666); err != nil {
			return "", "", err
		}
		argv = append(argv, "-e", "REGISTRY_AUTH=htpasswd", "-e", "REGISTRY_AUTH_HTPASSWD_REALM=fixture",
			"-e", "REGISTRY_AUTH_HTPASSWD_PATH=/auth/htpasswd")
	}
	fixtureRegistry, _ := c.Pins["fixture_registry"].(string)
	argv = append(argv, fixtureRegistry)
	if _, err := c.Command(ctx, argv, false, nil); err != nil {
		return "", "", err
	}
	c.Containers = append(c.Containers, name)
	if private {
		if _, err := c.Command(ctx, []string{"docker", "cp", folderPath(c.Scratch, "private-auth"), name + ":/auth"}, false, nil); err != nil {
			return "", "", err
		}
	}
	if _, err := c.Command(ctx, []string{"docker", "start", name}, false, nil); err != nil {
		return "", "", err
	}
	portOut, err := c.Command(ctx, []string{"docker", "port", name, "5000/tcp"}, false, nil)
	if err != nil {
		return "", "", err
	}
	portText := strings.TrimSpace(string(portOut))
	parts := strings.Split(portText, ":")
	port := parts[len(parts)-1]
	endpoint := "127.0.0.1:" + port
	c.Registries[endpoint] = name + ":5000"
	if err := c.AwaitRegistry(ctx, endpoint, private); err != nil {
		return "", "", err
	}
	return name, endpoint, nil
}

func folderPath(root, name string) string { return filepath.Join(root, name) }

func (c *Controls) AwaitRegistry(ctx context.Context, endpoint string, private bool) error {
	expected := "200"
	if private {
		expected = "401"
	}
	argv := []string{"curl", "-q", "--netrc-file", "/dev/null", "--silent", "--show-error",
		"--connect-timeout", "2", "--max-time", "3", "--output", "/dev/null", "--write-out", "%{http_code}",
		"http://" + endpoint + "/v2/"}
	for attempt := 0; attempt < 50; attempt++ {
		childCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		command := exec.CommandContext(childCtx, argv[0], argv[1:]...)
		command.Env = envSlice(PublicEnv())
		output, err := command.Output()
		cancel()
		if err == nil && string(output) == expected {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return errors.New("loopback registry readiness failed")
}

func (c *Controls) RestartRegistry(ctx context.Context, name string) (string, error) {
	for endpoint, container := range c.Registries {
		if container == name+":5000" {
			delete(c.Registries, endpoint)
		}
	}
	if _, err := c.Command(ctx, []string{"docker", "start", name}, false, nil); err != nil {
		return "", err
	}
	portOut, err := c.Command(ctx, []string{"docker", "port", name, "5000/tcp"}, false, nil)
	if err != nil {
		return "", err
	}
	portText := strings.TrimSpace(string(portOut))
	parts := strings.Split(portText, ":")
	endpoint := "127.0.0.1:" + parts[len(parts)-1]
	c.Registries[endpoint] = name + ":5000"
	if err := c.AwaitRegistry(ctx, endpoint, false); err != nil {
		return "", err
	}
	return endpoint, nil
}

func (c *Controls) Skopeo(ctx context.Context, argv []string, expectedFailure bool) ([]byte, error) {
	if _, err := exec.LookPath("skopeo"); err == nil {
		return c.Command(ctx, append([]string{"skopeo"}, argv...), expectedFailure, nil)
	}
	if c.Tool == "" {
		c.Tool = c.Prefix + "-skopeo"
		fixtureSkopeo, _ := c.Pins["fixture_skopeo"].(string)
		if _, err := c.Command(ctx, []string{"docker", "run", "-d", "--name", c.Tool, "--network", c.Network,
			"--entrypoint", "/bin/sh", fixtureSkopeo, "-c", "mkdir -p /work; sleep 7200"}, false, nil); err != nil {
			return nil, err
		}
		c.Containers = append(c.Containers, c.Tool)
	}
	translated := make([]string, 0, len(argv))
	type download struct{ remote, local string }
	downloads := make([]download, 0)
	for _, value := range argv {
		if strings.HasPrefix(value, "oci:") {
			pathAndTag := value[4:]
			index := strings.LastIndex(pathAndTag, ":")
			localPath := pathAndTag
			tag := ""
			if index >= 0 {
				localPath = pathAndTag[:index]
				tag = pathAndTag[index+1:]
			}
			remote := fmt.Sprintf("/work/oci-%d-%d", c.Sequence, len(translated))
			if _, err := os.Stat(localPath); err == nil {
				if _, err := c.Command(ctx, []string{"docker", "cp", localPath, c.Tool + ":" + remote}, false, nil); err != nil {
					return nil, err
				}
			} else {
				downloads = append(downloads, download{remote: remote, local: localPath})
			}
			value = "oci:" + remote + ":" + tag
		} else if strings.HasPrefix(value, "docker://") {
			endpoints := make([]string, 0, len(c.Registries))
			for endpoint := range c.Registries {
				endpoints = append(endpoints, endpoint)
			}
			sort.Strings(endpoints)
			for _, endpoint := range endpoints {
				value = strings.ReplaceAll(value, "docker://"+endpoint+"/", "docker://"+c.Registries[endpoint]+"/")
			}
		} else if strings.HasSuffix(value, "config.json") {
			if info, err := os.Stat(value); err == nil && info.Mode().IsRegular() {
				remote := fmt.Sprintf("/work/auth-%d.json", c.Sequence)
				if _, err := c.Command(ctx, []string{"docker", "cp", value, c.Tool + ":" + remote}, false, nil); err != nil {
					return nil, err
				}
				value = remote
			}
		}
		translated = append(translated, value)
	}
	commandArgs := append([]string{"docker", "exec", c.Tool, "skopeo"}, translated...)
	output, err := c.Command(ctx, commandArgs, expectedFailure, nil)
	if err != nil {
		return nil, err
	}
	if !expectedFailure {
		for _, item := range downloads {
			if _, err := c.Command(ctx, []string{"docker", "cp", c.Tool + ":" + item.remote, item.local}, false, nil); err != nil {
				return nil, err
			}
		}
	}
	return output, nil
}

func (c *Controls) MsbEnv(ctx context.Context, route string) (map[string]string, error) {
	if c.Msb == "" {
		return nil, errors.New("msb control requested without runtime")
	}
	if err := CheckSpace("/tmp", 64*1024*1024); err != nil {
		return nil, err
	}
	directory, err := os.MkdirTemp("/tmp", "a264-")
	if err != nil {
		return nil, err
	}
	c.Sampler.AddPath(directory)
	c.StateDirs = append(c.StateDirs, directory)
	if err := os.WriteFile(filepath.Join(directory, "config.json"), []byte("{}\n"), 0o666); err != nil {
		return nil, err
	}
	for _, name := range []string{"home", "state", "xdg"} {
		if err := os.Mkdir(filepath.Join(directory, name), 0o777); err != nil {
			return nil, err
		}
	}
	env := copyEnv(c.Env)
	env["HOME"] = filepath.Join(directory, "home")
	env["XDG_CONFIG_HOME"] = filepath.Join(directory, "xdg")
	env["XDG_CACHE_HOME"] = filepath.Join(directory, "xdg", "cache")
	env["MSB_HOME"] = filepath.Join(directory, "state")
	env["MSB_CONFIG_PATH"] = filepath.Join(directory, "config.json")
	env["MSB_PATH"] = c.Msb
	if env["MSB_LIBKRUNFW_PATH"] == "" {
		return nil, errors.New("explicit matching MSB_LIBKRUNFW_PATH required")
	}
	if err := CheckSpace(directory, 64*1024*1024); err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(c.Scratch, route+"-state.txt"), []byte(directory+"\n"), 0o666); err != nil {
		return nil, err
	}
	return env, nil
}

func (c *Controls) InspectMsb(ctx context.Context, reference string, graph ImageGraph, env map[string]string) error {
	output, err := c.Command(ctx, []string{c.Msb, "image", "inspect", "--format", "json", reference}, false, env)
	if err != nil {
		return err
	}
	value, err := decodeJSON(output)
	if err != nil {
		return err
	}
	return CheckMsbGraph(value, graph)
}

func (c *Controls) NegativeLoad(ctx context.Context, archive, name string) error {
	if _, err := VerifyArchive(archive, c.Graph); err != nil {
		content := err.Error() + "\n"
		if err := os.WriteFile(filepath.Join(c.Scratch, name+"-wrapper.log"), []byte(content), 0o666); err != nil {
			return err
		}
		c.Logs = append(c.Logs, name+"-wrapper.log")
	} else {
		return errors.New("archive wrapper accepted " + name)
	}
	if c.Msb == "" {
		return nil
	}
	env, err := c.MsbEnv(ctx, name)
	if err != nil {
		return err
	}
	ref := c.Prefix + ":" + name
	if _, err := c.Command(ctx, []string{c.Msb, "image", "load", "--input", archive, "--tag", ref}, true, env); err != nil {
		return err
	}
	_, err = c.Command(ctx, []string{c.Msb, "image", "inspect", "--format", "json", ref}, true, env)
	return err
}

func (c *Controls) Cleanup(ctx context.Context) error {
	commands := make([][]string, 0)
	for index := len(c.Containers) - 1; index >= 0; index-- {
		commands = append(commands, []string{"docker", "rm", "-f", "-v", c.Containers[index]})
	}
	for _, tag := range c.Images {
		commands = append(commands, []string{"docker", "image", "rm", tag})
	}
	if c.NetworkCreated {
		commands = append(commands, []string{"docker", "network", "rm", c.Network})
	}
	failures := make([]string, 0)
	if c.Sampling {
		if err := c.Sampler.Stop(); err != nil {
			failures = append(failures, err.Error())
		}
		c.Sampling = false
	}
	for _, argv := range commands {
		if _, err := c.Command(ctx, argv, false, nil); err != nil {
			failures = append(failures, err.Error())
		}
	}
	for _, directory := range c.StateDirs {
		if err := os.RemoveAll(directory); err != nil {
			failures = append(failures, "msb state cleanup failed: "+err.Error())
		}
	}
	if len(failures) > 0 {
		_ = os.Remove(filepath.Join(c.Scratch, "result.json"))
		return errors.New("owned cleanup failed: " + strings.Join(failures, "; "))
	}
	return nil
}

func toggleFirstByte(path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if len(data) == 0 {
		return errors.New("cannot flip empty file")
	}
	data[0] ^= 1
	return os.WriteFile(path, data, 0o600)
}

func copyTree(source, target string) error {
	return filepath.WalkDir(source, func(path string, entry fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		relative, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		destination := filepath.Join(target, relative)
		info, err := entry.Info()
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(destination, info.Mode().Perm())
		}
		if entry.Type()&os.ModeSymlink != 0 {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(destination, data, info.Mode().Perm())
	})
}

func (c *Controls) Execute(ctx context.Context, callerLayout string) error {
	if err := Native(c.Arch); err != nil {
		return err
	}
	c.Sampler.Start()
	c.Sampling = true
	if _, err := c.Command(ctx, []string{"docker", "network", "create", c.Network}, false, nil); err != nil {
		return err
	}
	c.NetworkCreated = true
	registry, endpoint, err := c.StartRegistry(ctx, false)
	if err != nil {
		return err
	}
	builderRaw, err := c.Command(ctx, []string{"docker", "context", "show"}, false, nil)
	if err != nil {
		return err
	}
	builder := strings.TrimSpace(string(builderRaw))
	inspected, err := c.Command(ctx, []string{"docker", "buildx", "inspect", builder}, false, nil)
	if err != nil {
		return err
	}
	if !regexp.MustCompile(`(?m)^Driver:\s+docker$`).Match(inspected) {
		return errors.New("daemon-backed OCI-capable driver required")
	}
	tag := c.Prefix + ":fixture"
	var layout string
	var graph ImageGraph
	if callerLayout == "" {
		layout = filepath.Join(c.Scratch, "layout")
		if _, err := c.Command(ctx, []string{"docker", "buildx", "build", "--builder", builder, "--platform",
			"linux/" + string(c.Arch), "--provenance=false", "--sbom=false", "-t", tag, "--output",
			"type=oci,dest=" + layout + ",tar=false,compression=gzip",
			filepath.Join(Root, "script", "test", "fixtures", "release-image")}, false, nil); err != nil {
			return err
		}
		graph, err = InventoryLayout(layout, c.Arch, false)
		if err != nil {
			return err
		}
		if err := NormalizeRoot(layout, graph); err != nil {
			return err
		}
		c.Images = append(c.Images, tag)
	} else {
		layout = resolvePathLenient(callerLayout)
		graph, err = InventoryLayout(layout, c.Arch, true)
		if err != nil {
			return err
		}
	}
	c.Graph = graph
	archiveDir := filepath.Join(c.Scratch, "archive")
	if _, err := c.Command(ctx, []string{"bash", filepath.Join(Root, "script", "release", "archive-oci.sh"),
		"--layout", layout, "--arch", string(c.Arch), "--out", archiveDir}, false, nil); err != nil {
		return err
	}
	archive := filepath.Join(archiveDir, "archive.oci.tar")
	if err := atomicJSON(filepath.Join(c.Scratch, "graph.json"), graph.JSON()); err != nil {
		return err
	}
	if callerLayout == "" {
		if _, err := c.Command(ctx, []string{"docker", "image", "load", "--input", archive}, false, nil); err != nil {
			return err
		}
		if _, err := c.Command(ctx, []string{"docker", "run", "--rm", "--network", "none", "--cap-drop", "ALL",
			"--user", "12345:23456", tag}, false, nil); err != nil {
			return err
		}
		unique := make(map[Descriptor]bool)
		for _, layer := range graph.Layers {
			unique[layer] = true
		}
		if len(unique) == len(graph.Layers) {
			return errors.New("R1 fixture did not exercise repeated empty layers") //nolint:staticcheck // frozen release diagnostic
		}
	}
	authConfig := filepath.Join(c.Scratch, "auth", "config.json")
	if _, err := c.Skopeo(ctx, []string{"copy", "--authfile", authConfig, "--preserve-digests",
		"--dest-tls-verify=false", "oci:" + layout + ":standard", "docker://" + endpoint + "/standard:probe"}, false); err != nil {
		return err
	}
	raw, err := c.Skopeo(ctx, []string{"inspect", "--raw", "--no-creds", "--tls-verify=false",
		"docker://" + endpoint + "/standard@" + graph.Manifest.Digest.String()}, false)
	if err != nil {
		return err
	}
	layoutManifest, err := os.ReadFile(graph.Manifest.Blob(layout))
	if err != nil {
		return err
	}
	if string(raw) != string(layoutManifest) {
		return errors.New("registry changed raw child manifest")
	}
	downloaded := filepath.Join(c.Scratch, "registry-copy")
	if _, err := c.Skopeo(ctx, []string{"copy", "--src-no-creds", "--src-tls-verify=false", "--preserve-digests",
		"docker://" + endpoint + "/standard@" + graph.Manifest.Digest.String(),
		"oci:" + downloaded + ":standard"}, false); err != nil {
		return err
	}
	downloadedGraph, err := InventoryLayout(downloaded, c.Arch, false)
	if err != nil {
		return err
	}
	if err := ComparePlatforms(ctx, graph, downloadedGraph); err != nil {
		return err
	}
	index, err := readJSON(filepath.Join(downloaded, "index.json"))
	if err != nil {
		return err
	}
	roots, err := sequence(index["manifests"], "index manifests")
	if err != nil {
		return err
	}
	if root, ok := roots[0].(map[string]any); ok {
		delete(root, "platform")
	}
	if err := atomicJSON(filepath.Join(downloaded, "index.json"), index); err != nil {
		return err
	}
	downloadedGraph, err = InventoryLayout(downloaded, c.Arch, false)
	if err != nil {
		return err
	}
	if err := ComparePlatforms(ctx, graph, downloadedGraph); err != nil {
		return err
	}
	if err := NormalizeRoot(downloaded, graph); err != nil {
		return err
	}
	if _, err := c.Command(ctx, []string{"bash", filepath.Join(Root, "script", "release", "archive-oci.sh"),
		"--layout", downloaded, "--arch", string(c.Arch), "--out", filepath.Join(c.Scratch, "roundtrip")}, false, nil); err != nil {
		return err
	}
	if c.Msb != "" {
		env, err := c.MsbEnv(ctx, "archive")
		if err != nil {
			return err
		}
		ref := c.Prefix + ":archive"
		if _, err := c.Command(ctx, []string{c.Msb, "image", "load", "--input", archive, "--tag", ref}, false, env); err != nil {
			return err
		}
		if err := c.InspectMsb(ctx, ref, graph, env); err != nil {
			return err
		}
		env, err = c.MsbEnv(ctx, "registry")
		if err != nil {
			return err
		}
		ref = endpoint + "/standard@" + graph.Manifest.Digest.String()
		if _, err := c.Command(ctx, []string{c.Msb, "image", "pull", "--insecure", ref}, false, env); err != nil {
			return err
		}
		if err := c.InspectMsb(ctx, ref, graph, env); err != nil {
			return err
		}
	}
	bad := filepath.Join(c.Scratch, "corrupt-layout")
	if err := copyTree(layout, bad); err != nil {
		return err
	}
	layer := graph.Layers[0].Blob(bad)
	if err := os.Chmod(layer, 0o600); err != nil {
		return err
	}
	if err := toggleFirstByte(layer); err != nil {
		return err
	}
	if _, err := InventoryLayout(bad, c.Arch, false); err == nil {
		return errors.New("corrupt compressed blob accepted")
	}
	badTar := filepath.Join(c.Scratch, "corrupt.tar")
	tarEnv := withEnv(c.Env, map[string]string{"COPYFILE_DISABLE": "1"})
	if _, err := c.Command(ctx, []string{"tar", "-C", bad, "-cf", badTar, "oci-layout", "index.json", "blobs"}, false, tarEnv); err != nil {
		return err
	}
	if err := c.NegativeLoad(ctx, badTar, "corrupt"); err != nil {
		return err
	}
	missing := filepath.Join(c.Scratch, "missing-blob-layout")
	if err := copyTree(layout, missing); err != nil {
		return err
	}
	if err := os.Remove(graph.Layers[0].Blob(missing)); err != nil {
		return err
	}
	missingTar := filepath.Join(c.Scratch, "missing-blob.tar")
	if _, err := c.Command(ctx, []string{"tar", "-C", missing, "-cf", missingTar, "oci-layout", "index.json", "blobs"}, false, tarEnv); err != nil {
		return err
	}
	if err := c.NegativeLoad(ctx, missingTar, "missing-blob"); err != nil {
		return err
	}
	truncated := filepath.Join(c.Scratch, "truncated.tar")
	archiveData, err := os.ReadFile(archive)
	if err != nil {
		return err
	}
	limit := 100
	if len(archiveData) < limit {
		limit = len(archiveData)
	}
	if err := os.WriteFile(truncated, archiveData[:limit], 0o666); err != nil {
		return err
	}
	if err := c.NegativeLoad(ctx, truncated, "truncated"); err != nil {
		return err
	}
	opposite := ArchAmd64
	if c.Arch == ArchAmd64 {
		opposite = ArchArm64
	}
	wrong := filepath.Join(c.Scratch, "wrong-arch")
	fixtureBase, _ := c.Pins["fixture_base"].(string)
	baseParts := strings.SplitN(fixtureBase, "@", 2)
	baseRef := "docker.io/library/alpine@" + baseParts[len(baseParts)-1]
	if _, err := c.Skopeo(ctx, []string{"--override-os", "linux", "--override-arch", string(opposite), "copy",
		"--src-no-creds", "--preserve-digests", "docker://" + baseRef, "oci:" + wrong + ":standard"}, false); err != nil {
		return err
	}
	wrongGraph, err := InventoryLayout(wrong, opposite, false)
	if err != nil {
		return err
	}
	if err := NormalizeRoot(wrong, wrongGraph); err != nil {
		return err
	}
	if _, err := c.Command(ctx, []string{"bash", filepath.Join(Root, "script", "release", "archive-oci.sh"),
		"--layout", wrong, "--arch", string(opposite), "--out", filepath.Join(c.Scratch, "wrong-archive")}, false, nil); err != nil {
		return err
	}
	if err := c.NegativeLoad(ctx, filepath.Join(c.Scratch, "wrong-archive", "archive.oci.tar"), "wrong-architecture"); err != nil {
		return err
	}
	_, privateEndpoint, err := c.StartRegistry(ctx, true)
	if err != nil {
		return err
	}
	credentials := base64.StdEncoding.EncodeToString([]byte("fixture:fixture-password"))
	authPath := filepath.Join(c.Scratch, "private-config.json")
	authPayload, _ := json.Marshal(map[string]any{"auths": map[string]any{
		privateEndpoint:               map[string]any{"auth": credentials},
		c.Registries[privateEndpoint]: map[string]any{"auth": credentials},
	}})
	if err := os.WriteFile(authPath, authPayload, 0o666); err != nil {
		return err
	}
	if _, err := c.Skopeo(ctx, []string{"copy", "--authfile", authPath, "--preserve-digests", "--dest-tls-verify=false",
		"oci:" + layout + ":standard", "docker://" + privateEndpoint + "/standard:partial"}, false); err != nil {
		return err
	}
	for _, pathName := range []string{"partial", "absent"} {
		if _, err := c.Skopeo(ctx, []string{"inspect", "--raw", "--no-creds", "--tls-verify=false",
			"docker://" + privateEndpoint + "/standard:" + pathName}, true); err != nil {
			return err
		}
	}
	raw, err = c.Skopeo(ctx, []string{"inspect", "--raw", "--authfile", authPath, "--tls-verify=false",
		"docker://" + privateEndpoint + "/standard:partial"}, false)
	if err != nil {
		return err
	}
	manifestBytes, err := os.ReadFile(graph.Manifest.Blob(layout))
	if err != nil {
		return err
	}
	if string(raw) != string(manifestBytes) {
		return errors.New("authorized partial ref changed")
	}
	if _, err := c.Skopeo(ctx, []string{"inspect", "--raw", "--authfile", authPath, "--tls-verify=false",
		"docker://" + privateEndpoint + "/standard:absent"}, true); err != nil {
		return err
	}
	probes := []struct {
		password string
		ref      string
		expected int
	}{
		{"wrong", "partial", 401},
		{"fixture-password", "partial", 200},
		{"fixture-password", "absent", 404},
	}
	for _, probe := range probes {
		bodyPath := filepath.Join(c.Scratch, fmt.Sprintf("auth-probe-%s-%s.json", probe.password, probe.ref))
		result, err := c.Command(ctx, []string{"curl", "-q", "--netrc-file", "/dev/null", "--silent",
			"--show-error", "--user", "fixture:" + probe.password, "--output", bodyPath, "--write-out", "%{http_code}",
			"--header", "Accept: " + ManifestMediaType,
			"http://" + privateEndpoint + "/v2/standard/manifests/" + probe.ref}, false, PublicEnv())
		if err != nil {
			return err
		}
		status, err := strconv.Atoi(strings.TrimSpace(string(result)))
		if err != nil || status != probe.expected {
			return errors.New("private registry authority/missing classification failed")
		}
		if probe.expected == 404 {
			value, err := readJSON(bodyPath)
			if err != nil {
				return err
			}
			errorList, err := sequence(value["errors"], "registry errors")
			if err != nil || len(errorList) == 0 {
				return errors.New("authorized missing manifest not classified")
			}
			entry, _ := errorList[0].(map[string]any)
			if entry["code"] != "MANIFEST_UNKNOWN" {
				return errors.New("authorized missing manifest not classified")
			}
		}
	}
	if _, err := c.Command(ctx, []string{"docker", "stop", registry}, false, nil); err != nil {
		return err
	}
	digestHex := graph.Layers[0].Digest.Hex()
	stored := "/var/lib/registry/docker/registry/v2/blobs/sha256/" + digestHex[:2] + "/" + digestHex + "/data"
	corrupt := filepath.Join(c.Scratch, "registry-corrupt-blob")
	if _, err := c.Command(ctx, []string{"docker", "cp", registry + ":" + stored, corrupt}, false, nil); err != nil {
		return err
	}
	if err := toggleFirstByte(corrupt); err != nil {
		return err
	}
	if _, err := c.Command(ctx, []string{"docker", "cp", corrupt, registry + ":" + stored}, false, nil); err != nil {
		return err
	}
	endpoint, err = c.RestartRegistry(ctx, registry)
	if err != nil {
		return err
	}
	if c.Tool != "" {
		if _, err := c.Command(ctx, []string{"docker", "rm", "-f", "-v", c.Tool}, false, nil); err != nil {
			return err
		}
		for index, container := range c.Containers {
			if container == c.Tool {
				c.Containers = append(c.Containers[:index], c.Containers[index+1:]...)
				break
			}
		}
		c.Tool = ""
	}
	cold := filepath.Join(c.Scratch, "corrupt-registry-cold")
	rejection, err := c.Skopeo(ctx, []string{"copy", "--src-no-creds", "--src-tls-verify=false", "--preserve-digests",
		"docker://" + endpoint + "/standard@" + graph.Manifest.Digest.String(),
		"oci:" + cold + ":standard"}, true)
	if err != nil {
		return err
	}
	lowered := strings.ToLower(string(rejection))
	if (!strings.Contains(lowered, "digest did not match") && !strings.Contains(lowered, "digest mismatch")) ||
		!strings.Contains(string(rejection), graph.Layers[0].Digest.String()) {
		return errors.New("cold registry rejection was not the expected corrupted blob digest mismatch")
	}
	if c.Msb != "" {
		env, err := c.MsbEnv(ctx, "corrupt-registry")
		if err != nil {
			return err
		}
		ref := endpoint + "/standard@" + graph.Manifest.Digest.String()
		if _, err := c.Command(ctx, []string{c.Msb, "image", "pull", "--insecure", ref}, true, env); err != nil {
			return err
		}
		if _, err := c.Command(ctx, []string{c.Msb, "image", "inspect", "--format", "json", ref}, true, env); err != nil {
			return err
		}
	}
	if err := RunHTTPControls(ctx); err != nil {
		return err
	}
	logs := make([]any, 0, len(c.Logs))
	for _, name := range c.Logs {
		part, err := Asset(filepath.Join(c.Scratch, name))
		if err != nil {
			return err
		}
		logs = append(logs, part.JSON())
	}
	result := map[string]any{
		"architecture":        string(c.Arch),
		"graph":               graph.JSON(),
		"fixture_only":        true,
		"msb_import_controls": c.Msb != "",
		"msb_boot":            "NOT RUN",
		"logs":                logs,
	}
	return atomicJSON(filepath.Join(c.Scratch, "result.json"), result)
}
