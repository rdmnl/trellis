// Package storagetest gives a test a place of its own in an object store:
// a prefix in a test bucket, whose objects and open uploads in parts are
// removed when the test ends.
//
// The store is TEST_STORAGE_URL when it is set: a STORAGE_URL with static
// keys, to a store the developer, a dev container, CI or a test harness of
// the repository's own runs (Garage, MinIO, a test bucket in S3):
//
//	TEST_STORAGE_URL=s3+http://KEY:SECRET@127.0.0.1:3900/test-bucket?region=garage
//
// Else it is the Container(), a Garage server with a bucket of its own,
// which storagetest starts with Docker on first use and leaves running, so
// later test runs start at once. With neither, a test fails: a passing run
// means the objects were stored. STORAGETEST_SKIP=1 skips such tests
// instead, on a machine without Docker; never where CI is set.
package storagetest

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/rdmnl/trellis/scaffold/overlay/base/internal/platform/storage"
)

// Image is the S3-compatible server the Container runs: Garage.
const Image = "dxflrs/garage:v2.5.0"

// The Container's bucket and key: a store for tests only, on 127.0.0.1.
const (
	bucket = "test"
	region = "garage"
	keyID  = "GK000000000000000000000001"
	secret = "0000000000000000000000000000000000000000000000000000000000000001"
)

// Container is the name of the test container of Image: started on first
// use and kept running, so later test runs start at once (remove it with
// docker rm -f). Every service on the machine shares it, each test in a
// prefix of its own.
func Container() string {
	sum := sha256.Sum256([]byte(Image))
	return "storagetest-garage-" + hex.EncodeToString(sum[:4])
}

// URL returns a STORAGE_URL for a prefix of the test's own, under the
// bucket's storagetest/ prefix, whose objects are removed when the test
// ends.
func URL(t testing.TB) string {
	t.Helper()
	u, err := url.Parse(storeURL(t))
	if err != nil {
		t.Fatal("storagetest: TEST_STORAGE_URL is not a URL")
	}
	id := make([]byte, 8)
	_, _ = rand.Read(id)
	u.Path = strings.TrimSuffix(u.Path, "/") + "/storagetest/" + hex.EncodeToString(id)
	scoped := u.String()
	t.Cleanup(func() { purge(t, scoped) })
	return scoped
}

// New returns module m's handle on a place of the test's own, with global
// as its declared global objects.
func New(t testing.TB, m string, global map[string]string) *storage.Bucket {
	t.Helper()
	c, err := storage.Open(t.Context(), URL(t))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Check(t.Context()); err != nil {
		t.Fatal(err)
	}
	return c.Module(m, global)
}

// purge removes every object, and aborts every upload in parts, under
// scoped's prefix.
func purge(t testing.TB, scoped string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	c, err := storage.Open(ctx, scoped)
	if err == nil {
		_, err = c.Purge(ctx)
	}
	if err != nil {
		t.Errorf("storagetest: clean up: %v", err)
	}
}

// Keys lists every key under scoped's prefix (a URL from URL), without
// it, for a test to see where a module's objects went.
func Keys(t testing.TB, scoped string) []string {
	t.Helper()
	c, err := storage.Open(t.Context(), scoped)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := c.Keys(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

var (
	once      sync.Once
	container string
	startErr  error
)

// storeURL is the store's URL: TEST_STORAGE_URL, else the Container's.
func storeURL(t testing.TB) string {
	t.Helper()
	if u := os.Getenv("TEST_STORAGE_URL"); u != "" {
		return u
	}
	once.Do(func() { container, startErr = startContainer() })
	if startErr != nil {
		skip := os.Getenv("STORAGETEST_SKIP") == "1"
		switch {
		case skip && os.Getenv("CI") != "":
			t.Fatalf("storagetest: no object store, and STORAGETEST_SKIP=1, which CI may not set: a test that passes in CI stored its objects (%v)", startErr)
		case skip:
			t.Skipf("storagetest: no object store; skipped, as STORAGETEST_SKIP=1 asks (%v)", startErr)
		}
		t.Fatalf("storagetest: no object store: set TEST_STORAGE_URL, or start Docker; STORAGETEST_SKIP=1 skips the test instead, outside CI (%v)", startErr)
	}
	return container
}

// startContainer starts the Container if it is not running, setting it up
// when this process made it, and returns its URL once its bucket answers.
// Test binaries run at once: one makes the container, and the others wait
// for its bucket.
func startContainer() (string, error) {
	if _, err := exec.LookPath("docker"); err != nil {
		return "", err
	}
	running, err := docker("inspect", "-f", "{{.State.Running}}", Container())
	switch {
	case errors.Is(err, errNoAnswer):
		return "", err
	case err != nil: // no such container yet
		if err := haveImage(downloadWithin); err != nil {
			return "", err
		}
		made, err := create()
		if err != nil {
			return "", err
		}
		if made {
			if err := setUp(); err != nil {
				// The next run starts afresh, unless the container stays.
				if _, rmErr := docker("rm", "-f", Container()); rmErr != nil {
					err = errors.Join(err, fmt.Errorf("remove it with docker rm -f %s: %w", Container(), rmErr))
				}
				return "", fmt.Errorf("set up %s: %w", Container(), err)
			}
		}
	case running != "true":
		if _, err := docker("start", Container()); err != nil {
			return "", err
		}
	}
	deadline := time.Now().Add(60 * time.Second)
	for {
		u, err := ready()
		if err == nil {
			return u, dropAbandonedUploads(u)
		}
		if time.Now().After(deadline) {
			return "", fmt.Errorf("container %s does not serve its bucket (remove it with docker rm -f %s): %w", Container(), Container(), err)
		}
		time.Sleep(250 * time.Millisecond)
	}
}

// create makes and starts the Container with its configuration, reporting
// whether this process made it: false when another test binary did first.
func create() (bool, error) {
	if _, err := docker("create", "--name", Container(), "-p", "127.0.0.1::3900", Image); err != nil {
		if strings.Contains(err.Error(), "already in use") {
			return false, nil
		}
		return false, err
	}
	config, err := os.CreateTemp("", "storagetest-*.toml")
	if err != nil {
		return true, err
	}
	defer os.Remove(config.Name())
	rpc := make([]byte, 32)
	_, _ = rand.Read(rpc)
	// LMDB takes concurrent writes: test binaries write at once.
	_, err = fmt.Fprintf(config, `metadata_dir = "/var/lib/garage/meta"
data_dir = "/var/lib/garage/data"
db_engine = "lmdb"
replication_factor = 1
rpc_bind_addr = "[::]:3901"
rpc_public_addr = "127.0.0.1:3901"
rpc_secret = "%x"

[s3_api]
s3_region = "%s"
api_bind_addr = "[::]:3900"
`, rpc, region)
	if cerr := config.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return true, err
	}
	if _, err := docker("cp", config.Name(), Container()+":/etc/garage.toml"); err != nil {
		return true, err
	}
	_, err = docker("start", Container())
	return true, err
}

// setUp gives the new Container's one node its role, then the bucket and
// the key that may use it.
func setUp() error {
	deadline := time.Now().Add(30 * time.Second)
	for {
		_, err := garage("status")
		if err == nil {
			break
		}
		if time.Now().After(deadline) {
			return err
		}
		time.Sleep(250 * time.Millisecond)
	}
	node, err := garage("node", "id", "-q")
	if err != nil {
		return err
	}
	node, _, _ = strings.Cut(node, "@")
	for _, args := range [][]string{
		{"layout", "assign", "-z", "local", "-c", "1G", node},
		{"layout", "apply", "--version", "1"},
		{"bucket", "create", bucket},
		{"key", "import", "--yes", "-n", "storagetest", keyID, secret},
		{"bucket", "allow", "--read", "--write", "--owner", bucket, "--key", keyID},
	} {
		if _, err := garage(args...); err != nil {
			return err
		}
	}
	return nil
}

// ready returns the Container's URL when its bucket answers.
func ready() (string, error) {
	addr, err := docker("port", Container(), "3900/tcp")
	if err != nil {
		return "", err
	}
	fields := strings.Fields(addr)
	if len(fields) == 0 {
		return "", errors.New("no port published yet")
	}
	u := fmt.Sprintf("s3+http://%s:%s@%s/%s?region=%s", keyID, secret, fields[0], bucket, region)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	c, err := storage.Open(ctx, u)
	if err != nil {
		return "", err
	}
	if err := c.Check(ctx); err != nil {
		return "", err
	}
	return u, nil
}

// dropAbandonedUploads gives the Container's bucket the rule a deployment's
// bucket has (storage.Audit): uploads in parts left open for a day are
// dropped. Setting it again changes nothing.
func dropAbandonedUploads(storeURL string) error {
	u, err := url.Parse(storeURL)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client := s3.New(s3.Options{
		Region: region, BaseEndpoint: aws.String("http://" + u.Host), UsePathStyle: true,
		Credentials: credentials.NewStaticCredentialsProvider(keyID, secret, ""),
	})
	_, err = client.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
		Bucket: aws.String(bucket),
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{{
			ID: aws.String("drop-abandoned-uploads"), Status: types.ExpirationStatusEnabled,
			Filter:                         &types.LifecycleRuleFilter{Prefix: aws.String("")},
			AbortIncompleteMultipartUpload: &types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(1)},
		}}},
	})
	if err != nil {
		return fmt.Errorf("set the rule dropping abandoned uploads: %w", err)
	}
	return nil
}

// garage runs Garage's command line in the Container.
func garage(args ...string) (string, error) {
	return docker(append([]string{"exec", Container(), "/garage"}, args...)...)
}

// How long Docker gets to answer, and to download the Image: less than go
// test gives a package by default (10 minutes), so that a test that waits
// for Docker says so.
const (
	answerWithin   = time.Minute
	downloadWithin = 5 * time.Minute
)

// errNoAnswer is Docker taking too long.
var errNoAnswer = errors.New("no answer from Docker in time")

// haveImage downloads the Image within limit when Docker does not have it.
// docker create would too, but silently, for as long as it takes.
func haveImage(limit time.Duration) error {
	if _, err := docker("image", "inspect", "-f", "{{.Id}}", Image); err == nil || errors.Is(err, errNoAnswer) {
		return err
	}
	fmt.Fprintf(os.Stderr, "storagetest: downloading the image %s, once\n", Image)
	if _, err := dockerWithin(limit, "pull", "-q", Image); err != nil {
		return fmt.Errorf("download the image (docker pull %s does it by hand): %w", Image, err)
	}
	return nil
}

func docker(args ...string) (string, error) { return dockerWithin(answerWithin, args...) }

func dockerWithin(limit time.Duration, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.WaitDelay = time.Second // for a process of its own that outlives it
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", fmt.Errorf("docker %s: %w (%s)", args[0], errNoAnswer, limit)
	}
	if err != nil {
		return "", fmt.Errorf("docker %s: %w: %s", args[0], err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}
