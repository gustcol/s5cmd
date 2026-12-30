package e2e

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
	"gotest.tools/v3/assert"
	"gotest.tools/v3/fs"
	"gotest.tools/v3/icmd"
)

var filterTreeNames = []string{
	"-dash.txt",
	"keep.txt",
	"log.tmp",
	"other/work/c.txt",
	"sp ace/d.txt",
	"work/a.txt",
	"work/it's here.txt",
	"work/notes.md",
	"work/sub/b.txt",
}

var filterCases = []struct {
	name    string
	flags   []string
	skipped []string
}{
	{
		name:    "exclude with a slash is anchored at the source root",
		flags:   []string{"--exclude", "work/*"},
		skipped: []string{"work/a.txt", "work/it's here.txt", "work/notes.md", "work/sub/b.txt"},
	},
	{
		name:    "exclude without a slash",
		flags:   []string{"--exclude", "*.tmp"},
		skipped: []string{"log.tmp"},
	},
	{
		name:    "exclude a name at the root only",
		flags:   []string{"--exclude", "keep.txt"},
		skipped: []string{"keep.txt"},
	},
	{
		name:    "several excludes and names that need quoting",
		flags:   []string{"--exclude", "work/sub/*", "--exclude", "sp ace/*", "--exclude", "work/it's here.txt", "--exclude", "-dash*"},
		skipped: []string{"-dash.txt", "sp ace/d.txt", "work/it's here.txt", "work/sub/b.txt"},
	},
	{
		name:    "include with a slash",
		flags:   []string{"--include", "work/*"},
		skipped: []string{"-dash.txt", "keep.txt", "log.tmp", "other/work/c.txt", "sp ace/d.txt"},
	},
	{
		name:    "include and exclude together",
		flags:   []string{"--include", "work/*", "--include", "*.tmp", "--exclude", "*.md", "--exclude", "work/sub/*"},
		skipped: []string{"-dash.txt", "keep.txt", "other/work/c.txt", "sp ace/d.txt", "work/notes.md", "work/sub/b.txt"},
	},
}

// wantedNames returns the names of the tree that are left after skipped.
func wantedNames(prefix string, skipped []string) []string {
	var names []string
next:
	for _, name := range filterTreeNames {
		for _, s := range skipped {
			if s == name {
				continue next
			}
		}
		names = append(names, prefix+name)
	}
	sort.Strings(names)
	return names
}

func writeNames(t *testing.T, root string, names []string, content string) {
	t.Helper()
	for _, name := range names {
		p := filepath.Join(root, filepath.FromSlash(name))
		assert.NilError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		assert.NilError(t, os.WriteFile(p, []byte(content), 0o644))
	}
}

// treeNames returns the files below root, sorted.
func treeNames(t *testing.T, root string) []string {
	t.Helper()
	var names []string
	err := filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if os.IsNotExist(err) && p == root {
			return nil
		}
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		names = append(names, filepath.ToSlash(rel))
		return err
	})
	assert.NilError(t, err)
	sort.Strings(names)
	return names
}

// bucketKeys returns the keys below prefix, sorted, without the prefix.
func bucketKeys(t *testing.T, client *s3.S3, bucket, prefix string) []string {
	t.Helper()
	var keys []string
	err := client.ListObjectsV2Pages(&s3.ListObjectsV2Input{
		Bucket: aws.String(bucket),
		Prefix: aws.String(prefix),
	}, func(p *s3.ListObjectsV2Output, _ bool) bool {
		for _, o := range p.Contents {
			keys = append(keys, strings.TrimPrefix(aws.StringValue(o.Key), prefix))
		}
		return true
	})
	assert.NilError(t, err)
	sort.Strings(keys)
	return keys
}

func filterArgs(command string, flags []string, src, dst string) []string {
	args := append([]string{command}, flags...)
	return append(args, src, dst)
}

// sync --exclude/--include match the name relative to the source root, which
// for these sources is also what cp matches.
func TestSyncFiltersUpload(t *testing.T) {
	t.Parallel()

	sources := []struct {
		src    string
		prefix string // of the keys in the bucket
		asCp   bool   // cp with the same arguments gives the same result
	}{
		{src: "dir/", asCp: true},
		{src: "dir", prefix: "dir/", asCp: true},
		{src: "dir/*", asCp: true},
		// cp compares the pattern with "./dir/", which no listed file
		// starts with.
		{src: "./dir/"},
		{src: "./dir", prefix: "dir/"},
	}

	for _, source := range sources {
		for _, tc := range filterCases {
			source, tc := source, tc
			t.Run(source.src+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				bucket := "filters-upload"
				createBucket(t, s3client, bucket)

				dir := fs.NewDir(t, "filters")
				defer dir.Remove()
				writeNames(t, dir.Join("dir"), filterTreeNames, "content")

				commands := []string{"sync"}
				if source.asCp {
					commands = append(commands, "cp")
				}
				for _, command := range commands {
					dst := "s3://" + bucket + "/" + command + "/"
					cmd := s5cmd(filterArgs(command, tc.flags, source.src, dst)...)
					result := icmd.RunCmd(cmd, withWorkingDir(dir))
					result.Assert(t, icmd.Success)

					got := bucketKeys(t, s3client, bucket, command+"/")
					assert.DeepEqual(t, got, wantedNames(source.prefix, tc.skipped))
				}
			})
		}
	}
}

func TestSyncFiltersDownloadAndS3ToS3(t *testing.T) {
	t.Parallel()

	sources := []struct{ name, prefix string }{
		{name: "bucket", prefix: ""},
		{name: "prefix", prefix: "root/deeper/"},
	}

	for _, source := range sources {
		for _, tc := range filterCases {
			source, tc := source, tc
			t.Run(source.name+" "+tc.name, func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				src, dst := "filters-src", "filters-dst"
				createBucket(t, s3client, src)
				createBucket(t, s3client, dst)
				for _, name := range filterTreeNames {
					putFile(t, s3client, src, source.prefix+name, "content")
				}

				dir := fs.NewDir(t, "filters")
				defer dir.Remove()

				pattern := "s3://" + src + "/" + source.prefix + "*"
				want := wantedNames("", tc.skipped)
				for _, command := range []string{"sync", "cp"} {
					cmd := s5cmd(filterArgs(command, tc.flags, pattern, command+"/")...)
					icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)
					assert.DeepEqual(t, treeNames(t, dir.Join(command)), want)

					cmd = s5cmd(filterArgs(command, tc.flags, pattern, "s3://"+dst+"/"+command+"/")...)
					icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)
					assert.DeepEqual(t, bucketKeys(t, s3client, dst, command+"/"), want)
				}
			})
		}
	}
}

// Excluded objects are left alone on both sides, and the others are still
// deleted.
func TestSyncFiltersWithDelete(t *testing.T) {
	t.Parallel()

	stale := []string{"stale.txt", "work/old.txt"}

	for _, src := range []string{"dir/", "dir/*"} {
		src := src
		t.Run(src, func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "filters-delete"
			createBucket(t, s3client, bucket)
			for _, name := range append([]string{"work/a.txt"}, stale...) {
				putFile(t, s3client, bucket, name, "old")
			}

			dir := fs.NewDir(t, "filters")
			defer dir.Remove()
			writeNames(t, dir.Join("dir"), []string{"keep.txt", "work/a.txt"}, "newer content")

			cmd := s5cmd("sync", "--delete", "--exclude", "work/*", src, "s3://"+bucket+"/")
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), []string{"keep.txt", "work/a.txt", "work/old.txt"})
			assert.Assert(t, ensureS3Object(s3client, bucket, "work/a.txt", "old"))
		})
	}
}

// An excluded object is not looked at further: no Glacier warning and no
// refusal of a key that cannot be written locally.
func TestSyncFiltersSkipBeforeOtherChecks(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t, withS3Backend("bolt"))
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "keep.txt", "content")
	putFile(t, s3client, bucket, "cold/a.txt", "content", putStorageClass("GLACIER"))
	putFile(t, s3client, bucket, "bad/../../b.txt", "content")

	dir := fs.NewDir(t, "filters")
	defer dir.Remove()

	cmd := s5cmd("sync", "--exclude", "cold/*", "--exclude", "bad/*", "s3://"+bucket+"/*", "out/")
	result := icmd.RunCmd(cmd, withWorkingDir(dir))
	result.Assert(t, icmd.Success)
	assert.Equal(t, result.Stderr(), "")
	assert.DeepEqual(t, treeNames(t, dir.Join("out")), []string{"keep.txt"})
}

// With a wildcard or a single object as the source, the names are relative to
// the last "/" before the wildcard, or are the name of the object. This is
// also where they end up in the destination.
func TestSyncFiltersPartialWildcardAndSingleObject(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := "filters-partial"
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "root/work/a.txt", "content")
	putFile(t, s3client, bucket, "root/work/b.md", "content")

	dir := fs.NewDir(t, "filters")
	defer dir.Remove()
	writeNames(t, dir.Join("dir"), []string{"work/a.txt", "work/b.md"}, "content")

	for i, src := range []string{"dir/w*", "s3://" + bucket + "/root/w*"} {
		dst := []string{"s3://" + bucket + "/up/", "down/"}[i]
		cmd := s5cmd("sync", "--exclude", "work/*.md", src, dst)
		icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)
	}
	assert.DeepEqual(t, bucketKeys(t, s3client, bucket, "up/"), []string{"work/a.txt"})
	assert.DeepEqual(t, treeNames(t, dir.Join("down")), []string{"work/a.txt"})

	for _, src := range []string{"dir/work/b.md", "s3://" + bucket + "/root/work/b.md"} {
		cmd := s5cmd("sync", "--exclude", "b.md", src, "single/")
		if strings.HasPrefix(src, "dir/") {
			cmd = s5cmd("sync", "--exclude", "b.md", src, "s3://"+bucket+"/single/")
		}
		icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)
	}
	assert.DeepEqual(t, bucketKeys(t, s3client, bucket, "single/"), []string(nil))
	assert.DeepEqual(t, treeNames(t, dir.Join("single")), []string(nil))
}

// For a directory written without a trailing slash, the destination names
// start with the directory. The patterns are relative to the directory when
// copying, so --delete looks at a destination name with and without it, and
// deletes only what is in scope both ways.
func TestSyncFiltersWithDeleteDirectoryWithoutSlash(t *testing.T) {
	t.Parallel()

	stale := []string{"dir/old.tmp", "dir/stale.txt", "dir/work/old.txt", "stale.txt", "work/old.txt"}

	testcases := []struct {
		flags []string
		left  []string // of the stale objects
	}{
		{
			flags: []string{"--exclude", "work/*", "--exclude", "*.tmp"},
			left:  []string{"dir/old.tmp", "dir/work/old.txt", "work/old.txt"},
		},
		{
			flags: []string{"--exclude", "dir/work/*"},
			left:  []string{"dir/work/old.txt"},
		},
		{
			flags: []string{"--include", "work/*"},
			left:  []string{"dir/old.tmp", "dir/stale.txt", "dir/work/old.txt", "stale.txt"},
		},
		{
			flags: []string{"--include", "*work/*"},
			left:  []string{"dir/old.tmp", "dir/stale.txt", "stale.txt"},
		},
	}

	for _, tc := range testcases {
		tc := tc
		t.Run(strings.Join(tc.flags, " "), func(t *testing.T) {
			t.Parallel()

			s3client, s5cmd := setup(t)
			bucket := "filters-noslash"
			createBucket(t, s3client, bucket)
			for _, name := range stale {
				putFile(t, s3client, bucket, name, "old")
			}

			dir := fs.NewDir(t, "filters")
			defer dir.Remove()
			writeNames(t, dir.Join("dir"), []string{"work/a.txt"}, "content")

			args := append([]string{"--delete"}, tc.flags...)
			cmd := s5cmd(filterArgs("sync", args, "dir", "s3://"+bucket+"/")...)
			icmd.RunCmd(cmd, withWorkingDir(dir)).Assert(t, icmd.Success)

			want := append([]string{}, tc.left...)
			for _, key := range bucketKeys(t, s3client, bucket, "") {
				if key == "dir/work/a.txt" {
					want = append(want, key)
				}
			}
			assert.DeepEqual(t, bucketKeys(t, s3client, bucket, ""), sorted(want))
		})
	}
}

// sorted returns a sorted copy of names.
func sorted(names []string) []string {
	out := append([]string{}, names...)
	sort.Strings(out)
	return out
}
