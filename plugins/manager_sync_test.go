package plugins

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/navidrome/navidrome/conf"
	"github.com/navidrome/navidrome/core/scrobbler"
	"github.com/navidrome/navidrome/model"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("syncPlugins", func() {
	var ctx context.Context
	var m *Manager
	var repo model.PluginRepository
	var folder string

	BeforeEach(func() {
		ctx = adminContext(GinkgoT().Context())
		folder = GinkgoT().TempDir()
		ds := newTestDataStore()
		repo = ds.Plugin()
		m = &Manager{ds: ds}
	})

	writePackage := func(name string) {
		GinkgoHelper()
		manifest := &Manifest{Name: "Test Plugin", Author: "Test Author", Version: "1.0.0"}
		wasm := []byte{0x00, 0x61, 0x73, 0x6d} // Minimal wasm header
		Expect(createTestPackage(filepath.Join(folder, name), manifest, wasm)).To(Succeed())
	}

	It("registers a plugin with a usable ID", func() {
		writePackage("my-plugin" + PackageExtension)

		Expect(m.syncPlugins(ctx, folder)).To(Succeed())

		_, err := repo.Get(ctx, "my-plugin")
		Expect(err).ToNot(HaveOccurred())
	})

	It("skips packages whose name yields a path-like ID", func() {
		writePackage("." + PackageExtension)
		writePackage(".." + PackageExtension)

		Expect(m.syncPlugins(ctx, folder)).To(Succeed())

		all, err := repo.GetAll(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(all).To(BeEmpty())
	})
})

var _ = Describe("removePluginFromDB", func() {
	var ctx context.Context
	var ds model.DataStore

	BeforeEach(func() {
		ctx = adminContext(GinkgoT().Context())
		ds = newTestDataStore()
		putUsers(ds, model.User{ID: "user1", UserName: "user1"})
		for _, id := range []string{"track1", "track2"} {
			Expect(ds.MediaFile().Put(ctx, &model.MediaFile{ID: id, Path: id + ".mp3", LibraryID: model.DefaultLibraryID})).To(Succeed())
		}
	})

	It("discards buffered scrobbles for the removed plugin", func() {
		buffer := ds.ScrobbleBuffer()
		Expect(buffer.Enqueue(ctx, "my-plugin", "user1", "track1", time.Now())).To(Succeed())
		Expect(buffer.Enqueue(ctx, "other-plugin", "user1", "track2", time.Now())).To(Succeed())

		plugin := model.Plugin{ID: "my-plugin", Enabled: false}
		repo := newTestDataStore(plugin).Plugin()

		// No broker: sendPluginRefreshEvent is nil-safe, and testBroker is
		// defined in manager_test.go, which is excluded on Windows.
		m := &Manager{ds: ds}
		Expect(m.removePluginFromDB(ctx, repo, &plugin)).To(Succeed())

		_, err := repo.Get(ctx, "my-plugin")
		Expect(err).To(MatchError(model.ErrNotFound))

		remaining, err := buffer.Length(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(remaining).To(Equal(int64(1)))
		entry, err := buffer.Next(ctx, "other-plugin", "user1")
		Expect(err).ToNot(HaveOccurred())
		Expect(entry).ToNot(BeNil(), "entries of other services must be kept")
	})

	It("keeps buffered scrobbles of a builtin scrobbler sharing the removed plugin's name", func() {
		scrobbler.Register("builtin-svc", func(model.DataStore) scrobbler.Scrobbler { return nil })
		buffer := ds.ScrobbleBuffer()
		Expect(buffer.Enqueue(ctx, "builtin-svc", "user1", "track1", time.Now())).To(Succeed())

		plugin := model.Plugin{ID: "builtin-svc", Enabled: false}
		repo := newTestDataStore(plugin).Plugin()

		m := &Manager{ds: ds}
		Expect(m.removePluginFromDB(ctx, repo, &plugin)).To(Succeed())

		remaining, err := buffer.Length(ctx)
		Expect(err).ToNot(HaveOccurred())
		Expect(remaining).To(Equal(int64(1)), "builtin scrobbler queue must not be wiped")
	})
})

var _ = Describe("plugin data lifecycle", func() {
	const pluginFile = "same-name" + PackageExtension

	var (
		ctx        context.Context
		m          *Manager
		repo       model.PluginRepository
		pluginsDir string
		dataDir    string
		wasmBytes  []byte
	)

	kvManifest := func(name, author, version string) *Manifest {
		return &Manifest{
			Name: name, Author: author, Version: version,
			Permissions: &Permissions{Kvstore: &KVStorePermission{}},
		}
	}

	writePlugin := func(manifest *Manifest) {
		GinkgoHelper()
		Expect(createTestPackage(filepath.Join(pluginsDir, pluginFile), manifest, wasmBytes)).To(Succeed())
	}

	type kvInput struct {
		Operation string `json:"operation"`
		Key       string `json:"key"`
		Value     []byte `json:"value,omitempty"`
	}
	type kvOutput struct {
		Value  []byte  `json:"value,omitempty"`
		Exists bool    `json:"exists,omitempty"`
		Error  *string `json:"error,omitempty"`
	}

	kvCall := func(op, key string, value []byte) *kvOutput {
		GinkgoHelper()
		m.mu.RLock()
		p := m.plugins["same-name"]
		m.mu.RUnlock()
		Expect(p).ToNot(BeNil(), "plugin must be loaded")

		instance, err := p.instance(ctx)
		Expect(err).ToNot(HaveOccurred())
		defer instance.Close(ctx)

		inputBytes, err := json.Marshal(kvInput{Operation: op, Key: key, Value: value})
		Expect(err).ToNot(HaveOccurred())
		_, outputBytes, err := instance.CallWithContext(ctx, "nd_test_kvstore", inputBytes)
		Expect(err).ToNot(HaveOccurred())

		var output kvOutput
		Expect(json.Unmarshal(outputBytes, &output)).To(Succeed())
		if output.Error != nil {
			Fail("kvstore call failed: " + *output.Error)
		}
		return &output
	}

	BeforeEach(func() {
		ctx = adminContext(GinkgoT().Context())
		pluginsDir = GinkgoT().TempDir()
		dataDir = GinkgoT().TempDir()
		conf.Update(func(c *conf.Options) {
			c.Plugins.Enabled = true
			c.Plugins.Folder = conf.NewDir(pluginsDir)
			c.Plugins.AutoReload = false
			c.DataFolder = conf.NewDir(dataDir)
		})

		pkg, err := openPackage(filepath.Join(testdataDir, "test-kvstore"+PackageExtension))
		Expect(err).ToNot(HaveOccurred())
		wasmBytes = pkg.WasmBytes

		ds := newTestDataStore()
		repo = ds.Plugin()
		m = &Manager{
			plugins:        make(map[string]*plugin),
			ds:             ds,
			metrics:        noopMetricsRecorder{},
			subsonicRouter: http.NotFoundHandler(),
		}
		DeferCleanup(func() {
			m.mu.RLock()
			var ids []string
			for id := range m.plugins {
				ids = append(ids, id)
			}
			m.mu.RUnlock()
			for _, id := range ids {
				_ = m.unloadPlugin(ctx, id)
			}
		})
	})

	pluginDataDir := func() string { return filepath.Join(dataDir, "plugins", "same-name") }

	installAndEnable := func(manifest *Manifest) {
		GinkgoHelper()
		writePlugin(manifest)
		Expect(m.syncPlugins(ctx, pluginsDir)).To(Succeed())
		Expect(m.EnablePlugin(ctx, "same-name")).To(Succeed())
	}

	It("does not let a different identity inherit KV state after uninstall and reinstall", func() {
		installAndEnable(kvManifest("Identity One", "Author One", "1.0.0"))
		kvCall("set", "state", []byte("owned-by-one"))

		// Uninstall, then install an unrelated plugin under the same file name
		Expect(os.Remove(filepath.Join(pluginsDir, pluginFile))).To(Succeed())
		Expect(m.syncPlugins(ctx, pluginsDir)).To(Succeed())
		_, err := repo.Get(ctx, "same-name")
		Expect(err).To(MatchError(model.ErrNotFound))
		_, err = os.Stat(pluginDataDir())
		Expect(os.IsNotExist(err)).To(BeTrue(), "removal must delete the plugin's data")

		installAndEnable(kvManifest("Identity Two", "Author Two", "1.0.0"))
		Expect(kvCall("get", "state", nil).Exists).To(BeFalse(),
			"the new identity must not read the previous plugin's KV state")
	})

	It("keeps the KV state across an in-place upgrade", func() {
		installAndEnable(kvManifest("Identity One", "Author One", "1.0.0"))
		kvCall("set", "state", []byte("owned-by-one"))

		installAndEnable(kvManifest("Identity One", "Author One", "2.0.0"))
		Expect(kvCall("get", "state", nil).Value).To(Equal([]byte("owned-by-one")))
	})

	It("does not let a replacement with a different identity inherit KV state", func() {
		installAndEnable(kvManifest("Identity One", "Author One", "1.0.0"))
		kvCall("set", "state", []byte("owned-by-one"))

		// Replace the file in place with an unrelated plugin, without uninstalling
		installAndEnable(kvManifest("Identity Two", "Author Two", "1.0.0"))
		Expect(kvCall("get", "state", nil).Exists).To(BeFalse(),
			"the replacement must not read the previous plugin's KV state")
	})

	It("retries the removal on the next sync when deleting the data fails", func() {
		if runtime.GOOS == "windows" {
			Skip("Windows does not block directory renames via chmod")
		}
		installAndEnable(kvManifest("Identity One", "Author One", "1.0.0"))
		kvCall("set", "state", []byte("owned-by-one"))

		Expect(os.Remove(filepath.Join(pluginsDir, pluginFile))).To(Succeed())

		// Simulate an interrupted removal: the data directory cannot be deleted
		Expect(os.Chmod(filepath.Join(dataDir, "plugins"), 0500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(filepath.Join(dataDir, "plugins"), 0700) })

		Expect(m.syncPlugins(ctx, pluginsDir)).To(Succeed())
		_, err := repo.Get(ctx, "same-name")
		Expect(err).ToNot(HaveOccurred(), "a failed data removal must keep the DB row for a retry")
		_, err = os.Stat(pluginDataDir())
		Expect(err).ToNot(HaveOccurred(), "a failed removal must not delete the data partially")

		// The next sync completes the removal
		Expect(os.Chmod(filepath.Join(dataDir, "plugins"), 0700)).To(Succeed())
		Expect(m.syncPlugins(ctx, pluginsDir)).To(Succeed())
		_, err = repo.Get(ctx, "same-name")
		Expect(err).To(MatchError(model.ErrNotFound))
		_, err = os.Stat(pluginDataDir())
		Expect(os.IsNotExist(err)).To(BeTrue())
	})
})

var _ = Describe("ComputeFileSHA256", func() {
	It("returns a consistent 64-char lowercase hex hash for the same file", func() {
		dir := GinkgoT().TempDir()
		ndpPath := filepath.Join(dir, "test.ndp")
		err := createTestPackage(ndpPath, &Manifest{Name: "S", Author: "a", Version: "1.0.0"}, []byte{0x00, 0x61, 0x73, 0x6d})
		Expect(err).ToNot(HaveOccurred())

		hash1, err := ComputeFileSHA256(ndpPath)
		Expect(err).ToNot(HaveOccurred())
		hash2, err := ComputeFileSHA256(ndpPath)
		Expect(err).ToNot(HaveOccurred())

		Expect(hash1).To(Equal(hash2))
		Expect(hash1).To(MatchRegexp(`^[0-9a-f]{64}$`))
	})

	It("returns an error for a non-existent path", func() {
		_, err := ComputeFileSHA256(filepath.Join(GinkgoT().TempDir(), "does-not-exist.ndp"))
		Expect(err).To(HaveOccurred())
	})
})
