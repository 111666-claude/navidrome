package plugins

import (
	"context"
	"os"
	"path/filepath"
	"runtime"

	"github.com/navidrome/navidrome/conf"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("pluginIdentity", func() {
	It("is stable across versions of the same plugin", func() {
		v1 := &Manifest{Name: "My Plugin", Author: "Me", Version: "1.0.0"}
		v2 := &Manifest{Name: "My Plugin", Author: "Me", Version: "2.0.0"}
		Expect(pluginIdentity(v1)).To(Equal(pluginIdentity(v2)))
	})

	It("differs for a different plugin", func() {
		a := &Manifest{Name: "My Plugin", Author: "Me", Version: "1.0.0"}
		b := &Manifest{Name: "My Plugin", Author: "Someone Else", Version: "1.0.0"}
		c := &Manifest{Name: "Other Plugin", Author: "Me", Version: "1.0.0"}
		Expect(pluginIdentity(a)).ToNot(Equal(pluginIdentity(b)))
		Expect(pluginIdentity(a)).ToNot(Equal(pluginIdentity(c)))
	})
})

var _ = Describe("preparePluginDataDir", func() {
	var ctx context.Context
	var dataFolder string

	manifestV1 := &Manifest{Name: "Plugin", Author: "Author", Version: "1.0.0"}
	manifestV2 := &Manifest{Name: "Plugin", Author: "Author", Version: "2.0.0"}
	manifestOther := &Manifest{Name: "Plugin", Author: "Another Author", Version: "1.0.0"}

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		dataFolder = GinkgoT().TempDir()
		conf.Update(func(c *conf.Options) { c.DataFolder = conf.NewDir(dataFolder) })
	})

	dataDir := func() string { return filepath.Join(dataFolder, "plugins", "my-plugin") }

	writeData := func(name, content string) {
		GinkgoHelper()
		Expect(os.MkdirAll(dataDir(), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dataDir(), name), []byte(content), 0600)).To(Succeed())
	}

	It("creates the directory with an identity marker", func() {
		Expect(preparePluginDataDir(ctx, "my-plugin", manifestV1)).To(Succeed())

		marker, err := os.ReadFile(filepath.Join(dataDir(), identityMarkerFile))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(marker)).To(Equal(pluginIdentity(manifestV1)))
	})

	It("keeps the data of the same identity across an upgrade", func() {
		Expect(preparePluginDataDir(ctx, "my-plugin", manifestV1)).To(Succeed())
		writeData("kvstore.db", "state")

		Expect(preparePluginDataDir(ctx, "my-plugin", manifestV2)).To(Succeed())

		Expect(os.ReadFile(filepath.Join(dataDir(), "kvstore.db"))).To(Equal([]byte("state")))
	})

	It("resets data owned by a different identity", func() {
		Expect(preparePluginDataDir(ctx, "my-plugin", manifestV1)).To(Succeed())
		writeData("kvstore.db", "state")

		Expect(preparePluginDataDir(ctx, "my-plugin", manifestOther)).To(Succeed())

		_, err := os.Stat(filepath.Join(dataDir(), "kvstore.db"))
		Expect(os.IsNotExist(err)).To(BeTrue(), "previous owner's data must be gone")
		marker, err := os.ReadFile(filepath.Join(dataDir(), identityMarkerFile))
		Expect(err).ToNot(HaveOccurred())
		Expect(string(marker)).To(Equal(pluginIdentity(manifestOther)))
	})

	It("adopts data written before identity tracking existed", func() {
		writeData("kvstore.db", "legacy state")

		Expect(preparePluginDataDir(ctx, "my-plugin", manifestV1)).To(Succeed())

		Expect(os.ReadFile(filepath.Join(dataDir(), "kvstore.db"))).To(Equal([]byte("legacy state")))
	})

	It("fails instead of serving foreign data when the reset is impossible", func() {
		if runtime.GOOS == "windows" {
			Skip("Windows does not block directory renames via chmod")
		}
		Expect(preparePluginDataDir(ctx, "my-plugin", manifestV1)).To(Succeed())
		writeData("kvstore.db", "state")
		Expect(os.Chmod(filepath.Dir(dataDir()), 0500)).To(Succeed())
		DeferCleanup(func() { _ = os.Chmod(filepath.Dir(dataDir()), 0700) })

		Expect(preparePluginDataDir(ctx, "my-plugin", manifestOther)).ToNot(Succeed())

		Expect(os.ReadFile(filepath.Join(dataDir(), "kvstore.db"))).To(Equal([]byte("state")),
			"failed reset must leave the previous data untouched")
	})
})

var _ = Describe("removePluginData", func() {
	var ctx context.Context
	var dataFolder string

	BeforeEach(func() {
		ctx = GinkgoT().Context()
		dataFolder = GinkgoT().TempDir()
		conf.Update(func(c *conf.Options) { c.DataFolder = conf.NewDir(dataFolder) })
	})

	dataDir := func(id string) string { return filepath.Join(dataFolder, "plugins", id) }

	It("removes the plugin's data directory and its contents", func() {
		Expect(os.MkdirAll(dataDir("my-plugin"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dataDir("my-plugin"), "kvstore.db"), []byte("state"), 0600)).To(Succeed())

		Expect(removePluginData(ctx, "my-plugin")).To(Succeed())

		_, err := os.Stat(dataDir("my-plugin"))
		Expect(os.IsNotExist(err)).To(BeTrue())
		entries, err := os.ReadDir(filepath.Dir(dataDir("my-plugin")))
		Expect(err).ToNot(HaveOccurred())
		Expect(entries).To(BeEmpty(), "no quarantine leftover may remain")
	})

	It("succeeds when the plugin has no data", func() {
		Expect(removePluginData(ctx, "my-plugin")).To(Succeed())
	})

	It("does not touch other plugins' data", func() {
		Expect(os.MkdirAll(dataDir("my-plugin"), 0700)).To(Succeed())
		Expect(os.MkdirAll(dataDir("other-plugin"), 0700)).To(Succeed())
		Expect(os.WriteFile(filepath.Join(dataDir("other-plugin"), "kvstore.db"), []byte("state"), 0600)).To(Succeed())

		Expect(removePluginData(ctx, "my-plugin")).To(Succeed())

		Expect(os.ReadFile(filepath.Join(dataDir("other-plugin"), "kvstore.db"))).To(Equal([]byte("state")))
	})

	It("refuses a path-like plugin ID", func() {
		Expect(os.MkdirAll(dataDir("my-plugin"), 0700)).To(Succeed())

		Expect(removePluginData(ctx, "..")).ToNot(Succeed())

		_, err := os.Stat(dataDir("my-plugin"))
		Expect(err).ToNot(HaveOccurred(), "no directory may be removed for an invalid ID")
	})
})
