package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"

	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

// names that a command line has to quote with care.
var awkwardNames = []string{
	"tab\there.txt",
	"new\nline.txt",
	"blank\n\nline.txt",
	"carriage\rreturn.txt",
	"Screenshot at 9.41\u202fPM.png",
	`double"quote.txt`,
	"single'quote.txt",
	`back\slash.txt`,
	`literal\t.txt`,
	"$HOME.txt",
	"`id`.txt",
	"-dash.txt",
	"#hash.txt",
	"emoji\U0001F600.txt",
	" leading space.txt",
	"trailing space.txt ",
	"glob*?[1].txt",
	"sub dir\twith tab/-x 'y'.txt",
}

func writeTree(t *testing.T, root string, names []string) {
	t.Helper()
	for _, name := range names {
		path := filepath.Join(root, filepath.FromSlash(name))
		assert.NilError(t, os.MkdirAll(filepath.Dir(path), 0o755))
		assert.NilError(t, os.WriteFile(path, []byte("content of "+name), 0o644))
	}
}

func assertTree(t *testing.T, root string, names []string) {
	t.Helper()
	want := map[string]string{}
	for _, name := range names {
		want[name] = "content of " + name
	}
	got := map[string]string{}
	err := filepath.Walk(root, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		content, err := os.ReadFile(path)
		got[filepath.ToSlash(rel)] = string(content)
		return err
	})
	assert.NilError(t, err)
	assert.DeepEqual(t, got, want)
}

func listKeys(t *testing.T, client *s3.S3, bucket string) map[string]bool {
	t.Helper()
	out, err := client.ListObjectsV2(&s3.ListObjectsV2Input{Bucket: aws.String(bucket)})
	assert.NilError(t, err)
	keys := map[string]bool{}
	for _, object := range out.Contents {
		keys[aws.StringValue(object.Key)] = true
	}
	return keys
}

func TestSyncAwkwardNamesBothWays(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("most of these are not file names on Windows")
	}

	s3client, s5cmd := setup(t, withS3Backend("mem"))
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)

	srcdir, dstdir := t.TempDir(), t.TempDir()
	writeTree(t, srcdir, awkwardNames)
	remote := fmt.Sprintf("s3://%v/p/", bucket)

	// upload
	icmd.RunCmd(s5cmd("sync", srcdir+"/", remote)).Assert(t, icmd.Success)
	keys := listKeys(t, s3client, bucket)
	for _, name := range awkwardNames {
		assert.Check(t, keys["p/"+name], "not uploaded: %q", name)
	}

	// upload again with --delete: the stale objects go, the rest stays
	stale := []string{"stale\ttab", "stale\nline", "stale\u202f", "stale 'q'", "-stale"}
	for _, name := range stale {
		putFile(t, s3client, bucket, "p/"+name, "stale")
	}
	icmd.RunCmd(s5cmd("sync", "--delete", srcdir+"/", remote)).Assert(t, icmd.Success)
	keys = listKeys(t, s3client, bucket)
	assert.Check(t, len(keys) == len(awkwardNames), "keys: %q", keys)

	// download, with stale local files of the same kind
	writeTree(t, dstdir, stale)
	icmd.RunCmd(s5cmd("sync", "--delete", remote+"*", dstdir+"/")).Assert(t, icmd.Success)
	assertTree(t, dstdir, awkwardNames)
}

// A relative source puts the file name at the start of the argument.
func TestSyncRelativeNamesStartingWithDash(t *testing.T) {
	t.Parallel()

	if runtime.GOOS == "windows" {
		t.Skip("symlink free, but the working directory handling differs")
	}

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)

	srcdir := t.TempDir()
	writeTree(t, srcdir, []string{"-dash.txt", "--raw.txt"})

	cmd := s5cmd("sync", ".", fmt.Sprintf("s3://%v/", bucket))
	cmd.Dir = srcdir
	icmd.RunCmd(cmd).Assert(t, icmd.Success)

	keys := listKeys(t, s3client, bucket)
	assert.Check(t, keys["-dash.txt"] && keys["--raw.txt"], "keys: %q", keys)
}

// Flag values are passed on to the generated commands.
func TestSyncPassesAwkwardFlagValues(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)

	srcdir := t.TempDir()
	writeTree(t, srcdir, []string{"keep.txt", "it's not.txt"})

	const disposition = "attachment; filename=\"it's $1.txt\""
	result := icmd.RunCmd(s5cmd("sync", "--content-disposition", disposition, "--exclude", "*it's*", srcdir+"/", fmt.Sprintf("s3://%v/", bucket)))
	result.Assert(t, icmd.Success)

	out, err := s3client.HeadObject(&s3.HeadObjectInput{Bucket: aws.String(bucket), Key: aws.String("keep.txt")})
	assert.NilError(t, err)
	assert.Equal(t, aws.StringValue(out.ContentDisposition), disposition)
	assert.Equal(t, len(listKeys(t, s3client, bucket)), 1)
}

// Run files written by people use these forms. They must keep their meaning.
func TestRunQuotingForms(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)

	forms := []struct{ written, key string }{
		{`bare.txt`, "bare.txt"},
		{`"double quoted.txt"`, "double quoted.txt"},
		{`'single quoted.txt'`, "single quoted.txt"},
		{`back\ slash.txt`, "back slash.txt"},
		{`"esc\"aped.txt"`, `esc"aped.txt`},
		{`"kept\t.txt"`, `kept\t.txt`},
		{`'lit\n.txt'`, `lit\n.txt`},
		{`"do$llar` + "`" + `.txt"`, "do$llar`.txt"},
		{`'it'\''s.txt'`, "it's.txt"},
		{`con"cat"'enated'.txt`, "concatenated.txt"},
		{`"#not a comment.txt"`, "#not a comment.txt"},
		{"\"real\ttab.txt\"", "real\ttab.txt"},
		{"'nnbsp\u202f.txt'", "nnbsp\u202f.txt"},
	}

	source := filepath.Join(t.TempDir(), "source")
	assert.NilError(t, os.WriteFile(source, []byte("content"), 0o644))

	var lines []string
	for _, form := range forms {
		lines = append(lines, fmt.Sprintf("cp %v s3://%v/%v", filepath.ToSlash(source), bucket, form.written))
	}
	lines = append(lines, "  # a comment with an unbalanced ' quote")

	result := icmd.RunCmd(s5cmd("run"), icmd.WithStdin(strings.NewReader(strings.Join(lines, "\n"))))
	result.Assert(t, icmd.Success)

	keys := listKeys(t, s3client, bucket)
	for _, form := range forms {
		assert.Check(t, keys[form.key], "%v did not create %q", form.written, form.key)
	}
	assert.Equal(t, len(keys), len(forms))
}

// A person's unfinished quote is an error on its line, it does not swallow the
// lines that follow.
func TestRunUnterminatedQuoteStaysAnError(t *testing.T) {
	t.Parallel()

	s3client, s5cmd := setup(t)
	bucket := s3BucketFromTestName(t)
	createBucket(t, s3client, bucket)
	putFile(t, s3client, bucket, "file.txt", "content")

	input := fmt.Sprintf("ls \"s3://%[1]v/file.txt\nls s3://%[1]v/file.txt\"\n", bucket)
	result := icmd.RunCmd(s5cmd("run"), icmd.WithStdin(strings.NewReader(input)))
	result.Assert(t, icmd.Expected{ExitCode: 1})
	assert.Equal(t, result.Stdout(), "")
}
