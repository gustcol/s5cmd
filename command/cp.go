package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"

	"github.com/hashicorp/go-multierror"
	"github.com/urfave/cli/v2"

	errorpkg "github.com/peak/s5cmd/v2/error"
	"github.com/peak/s5cmd/v2/log"
	"github.com/peak/s5cmd/v2/log/stat"
	"github.com/peak/s5cmd/v2/parallel"
	"github.com/peak/s5cmd/v2/progressbar"
	"github.com/peak/s5cmd/v2/storage"
	"github.com/peak/s5cmd/v2/storage/url"
)

const (
	defaultCopyConcurrency = 5
	defaultPartSize        = 50 // MiB
	megabytes              = 1024 * 1024
	kilobytes              = 1024
)

const (
	metadataDirectiveCopy    = "COPY"
	metadataDirectiveReplace = "REPLACE"
)

var copyHelpTemplate = `Name:
	{{.HelpName}} - {{.Usage}}

Usage:
	{{.HelpName}} [options] source destination

Options:
	{{range .VisibleFlags}}{{.}}
	{{end}}
Examples:
	01. Download an S3 object to working directory
		 > s5cmd {{.HelpName}} s3://bucket/prefix/object.gz .

	02. Download an S3 object and rename
		 > s5cmd {{.HelpName}} s3://bucket/prefix/object.gz myobject.gz

	03. Download all S3 objects to a directory
		 > s5cmd {{.HelpName}} "s3://bucket/*" target-directory/

	04. Download an S3 object from a public bucket
		 > s5cmd --no-sign-request {{.HelpName}} s3://bucket/prefix/object.gz .

	05. Upload a file to S3 bucket
		 > s5cmd {{.HelpName}} myfile.gz s3://bucket/

	06. Upload matching files to S3 bucket
		 > s5cmd {{.HelpName}} "dir/*.gz" s3://bucket/

	07. Upload all files in a directory to S3 bucket recursively
		 > s5cmd {{.HelpName}} dir/ s3://bucket/

	08. Copy S3 object to another bucket
		 > s5cmd {{.HelpName}} s3://bucket/object s3://target-bucket/prefix/object

	09. Copy matching S3 objects to another bucket
		 > s5cmd {{.HelpName}} "s3://bucket/*.gz" s3://target-bucket/prefix/

	10. Copy files in a directory to S3 prefix if not found on target
		 > s5cmd {{.HelpName}} -n -s -u dir/ s3://bucket/target-prefix/

	11. Copy files in an S3 prefix to another S3 prefix if not found on target
		 > s5cmd {{.HelpName}} -n -s -u "s3://bucket/source-prefix/*" s3://bucket/target-prefix/

	12. Perform KMS Server Side Encryption of the object(s) at the destination
		 > s5cmd {{.HelpName}} --sse aws:kms s3://bucket/object s3://target-bucket/prefix/object

	13. Perform KMS-SSE of the object(s) at the destination using customer managed Customer Master Key (CMK) key id
		 > s5cmd {{.HelpName}} --sse aws:kms --sse-kms-key-id <your-kms-key-id> s3://bucket/object s3://target-bucket/prefix/object

	14. Force transfer of GLACIER objects with a prefix whether they are restored or not
		 > s5cmd {{.HelpName}} --force-glacier-transfer "s3://bucket/prefix/*" target-directory/

	15. Upload a file to S3 bucket with public read s3 acl
		 > s5cmd {{.HelpName}} --acl "public-read" myfile.gz s3://bucket/

	16. Upload a file to S3 bucket with expires header
		 > s5cmd {{.HelpName}} --expires "2024-10-01T20:30:00Z" myfile.gz s3://bucket/

	17. Upload a file to S3 bucket with cache-control header
		 > s5cmd {{.HelpName}} --cache-control "public, max-age=345600" myfile.gz s3://bucket/

	18. Copy all files to S3 bucket but exclude the ones with txt and gz extension
		 > s5cmd {{.HelpName}} --exclude "*.txt" --exclude "*.gz" dir/ s3://bucket

	19. Copy all files from S3 bucket to another S3 bucket but exclude the ones starts with log
		 > s5cmd {{.HelpName}} --exclude "log*" "s3://bucket/*" s3://destbucket

	20. Copy all files from S3 bucket to another S3 bucket but only the ones starts with log
		 > s5cmd {{.HelpName}} --include "log*" "s3://bucket/*" s3://destbucket

	21. Download an S3 object from a requester pays bucket
		 > s5cmd --request-payer=requester {{.HelpName}} s3://bucket/prefix/object.gz .

	22. Upload a file to S3 with a content-type and content-encoding header
		 > s5cmd --content-type "text/css" --content-encoding "br" myfile.css.br s3://bucket/

	23. Download the specific version of a remote object to working directory
		 > s5cmd {{.HelpName}} --version-id VERSION_ID s3://bucket/prefix/object .

	24. Pass arbitrary metadata to the object during upload or copy
		 > s5cmd {{.HelpName}} --metadata "camera=Nixon D750" --metadata "imageSize=6032x4032" flowers.png s3://bucket/prefix/flowers.png
`

func NewSharedFlags() []cli.Flag {
	return []cli.Flag{
		&cli.BoolFlag{
			Name:  "no-follow-symlinks",
			Usage: "do not follow symbolic links",
		},
		&cli.StringFlag{
			Name:  "storage-class",
			Usage: "set storage class for target ('STANDARD','REDUCED_REDUNDANCY','GLACIER','STANDARD_IA','ONEZONE_IA','INTELLIGENT_TIERING','DEEP_ARCHIVE')",
		},
		&cli.IntFlag{
			Name:    "concurrency",
			Aliases: []string{"c"},
			Value:   defaultCopyConcurrency,
			Usage:   "number of concurrent parts transferred between host and remote server",
		},
		&cli.IntFlag{
			Name:    "part-size",
			Aliases: []string{"p"},
			Value:   defaultPartSize,
			Usage:   "size of each part transferred between host and remote server, in MiB",
		},
		&MapFlag{
			Name:  "metadata",
			Usage: "set arbitrary metadata for the object, e.g. --metadata 'foo=bar' --metadata 'fizz=buzz'",
		},
		&cli.GenericFlag{
			Name:  "metadata-directive",
			Usage: "set metadata directive for the object: COPY or REPLACE",
			Value: &EnumValue{
				Enum:    []string{metadataDirectiveCopy, metadataDirectiveReplace, ""},
				Default: "",
				ConditionFunction: func(str, target string) bool {
					return strings.EqualFold(target, str)
				},
			},
		},
		&cli.StringFlag{
			Name:  "checksum-algorithm",
			Usage: "upload with an additional checksum that S3 verifies and stores with the object: CRC32C, CRC32, SHA256 or SHA1; reads each file one more time to compute it",
		},
		&cli.StringFlag{
			Name:  "summary-json",
			Usage: "write a JSON summary of the job (counts and bytes copied, skipped, failed and deleted, duration, throughput, first errors) to the given file when the command ends",
		},
		&cli.BoolFlag{
			Name:  "verify",
			Usage: "after a download, check the local file against the checksum or ETag of the object and fail if they differ; reads each file one more time",
		},
		&cli.BoolFlag{
			Name:  "verify-strict",
			Usage: "like --verify, but also fail (and remove the downloaded file) when the object has nothing the file can be checked against",
		},
		&cli.StringFlag{
			Name:  "sse",
			Usage: "perform server side encryption of the data at its destination, e.g. aws:kms",
		},
		&cli.StringFlag{
			Name:  "sse-kms-key-id",
			Usage: "customer master key (CMK) id for SSE-KMS encryption; leave it out if server-side generated key is desired",
		},
		&cli.StringFlag{
			Name:  "acl",
			Usage: "set acl for target: defines granted accesses and their types on different accounts/groups, e.g. cp --acl 'public-read'",
		},
		&cli.StringFlag{
			Name:  "cache-control",
			Usage: "set cache control for target: defines cache control header for object, e.g. cp --cache-control 'public, max-age=345600'",
		},
		&cli.StringFlag{
			Name:  "expires",
			Usage: "set expires for target (uses RFC3339 format): defines expires header for object, e.g. cp  --expires '2024-10-01T20:30:00Z'",
		},
		&cli.BoolFlag{
			Name:  "force-glacier-transfer",
			Usage: "force transfer of glacier objects whether they are restored or not",
		},
		&cli.BoolFlag{
			Name:  "ignore-glacier-warnings",
			Usage: "turns off glacier warnings: ignore errors encountered during copying, downloading and moving glacier objects",
		},
		&cli.StringFlag{
			Name:  "source-region",
			Usage: "set the region of source bucket; the region of the source bucket will be automatically discovered if --source-region is not specified",
		},
		&cli.StringFlag{
			Name:  "destination-region",
			Usage: "set the region of destination bucket: the region of the destination bucket will be automatically discovered if --destination-region is not specified",
		},
		&cli.StringSliceFlag{
			Name:  "exclude",
			Usage: "exclude objects with given pattern",
		},
		&cli.StringSliceFlag{
			Name:  "include",
			Usage: "include objects with given pattern",
		},
		&cli.BoolFlag{
			Name:  "raw",
			Usage: "disable the wildcard operations, useful with filenames that contains glob characters",
		},
		&cli.StringFlag{
			Name:  "content-type",
			Usage: "set content type for target: defines content type header for object, e.g. --content-type text/plain",
		},
		&cli.StringFlag{
			Name:  "content-encoding",
			Usage: "set content encoding for target: defines content encoding header for object, e.g. --content-encoding gzip",
		},
		&cli.StringFlag{
			Name:  "content-disposition",
			Usage: "set content disposition for target: defines content disposition header for object, e.g. --content-disposition 'attachment; filename=\"filename.jpg\"'",
		},
		&cli.IntFlag{
			Name:        "no-such-upload-retry-count",
			Usage:       "number of times that a request will be retried on NoSuchUpload error; you should not use this unless you really know what you're doing",
			DefaultText: "0",
			Hidden:      true,
		},
	}
}

func NewCopyCommandFlags() []cli.Flag {
	copyFlags := []cli.Flag{
		&cli.BoolFlag{
			Name:    "flatten",
			Aliases: []string{"f"},
			Usage:   "flatten directory structure of source, starting from the first wildcard",
		},
		&cli.BoolFlag{
			Name:    "no-clobber",
			Aliases: []string{"n"},
			Usage:   "do not overwrite destination if already exists",
		},
		&cli.BoolFlag{
			Name:    "if-size-differ",
			Aliases: []string{"s"},
			Usage:   "only overwrite destination if size differs",
		},
		&cli.BoolFlag{
			Name:    "if-source-newer",
			Aliases: []string{"u"},
			Usage:   "only overwrite destination if source modtime is newer",
		},
		&cli.StringFlag{
			Name:  "version-id",
			Usage: "use the specified version of an object",
		},
		&cli.BoolFlag{
			Name:   "checksum",
			Usage:  "only overwrite destination if the content differs (used by sync --checksum)",
			Hidden: true,
		},
		&cli.BoolFlag{
			Name:    "show-progress",
			Aliases: []string{"sp"},
			Usage:   "show a progress bar",
		},
	}
	sharedFlags := NewSharedFlags()
	return append(copyFlags, sharedFlags...)
}

func NewCopyCommand() *cli.Command {
	cmd := &cli.Command{
		Name:               "cp",
		HelpName:           "cp",
		Usage:              "copy objects",
		Flags:              NewCopyCommandFlags(),
		CustomHelpTemplate: copyHelpTemplate,
		Before: func(c *cli.Context) error {
			err := validateCopyCommand(c)
			if err != nil {
				printError(commandFromContext(c), c.Command.Name, err)
			}
			return err
		},
		Action: func(c *cli.Context) (err error) {
			defer stat.Collect(c.Command.FullName(), &err)()
			defer startSummary(c, &err)()

			// don't delete source
			copy, err := NewCopy(c, false)
			if err != nil {
				return err
			}
			return copy.Run(c.Context)
		},
	}

	cmd.BashComplete = getBashCompleteFn(cmd, false, false)
	return cmd
}

// Copy holds copy operation flags and states.
type Copy struct {
	src         *url.URL
	dst         *url.URL
	op          string
	fullCommand func() string

	deleteSource bool

	// flags
	noClobber             bool
	ifSizeDiffer          bool
	ifSourceNewer         bool
	checksum              bool
	flatten               bool
	followSymlinks        bool
	storageClass          storage.StorageClass
	encryptionMethod      string
	encryptionKeyID       string
	acl                   string
	forceGlacierTransfer  bool
	ignoreGlacierWarnings bool
	exclude               []string
	include               []string
	cacheControl          string
	expires               string
	contentType           string
	contentEncoding       string
	contentDisposition    string
	metadata              map[string]string
	metadataDirective     string
	checksumAlgorithm     storage.ChecksumAlgorithm
	verify                bool
	verifyStrict          bool
	showProgress          bool
	progressbar           progressbar.ProgressBar

	// patterns
	excludePatterns []*regexp.Regexp
	includePatterns []*regexp.Regexp

	// region settings
	srcRegion string
	dstRegion string

	// s3 options
	concurrency int
	partSize    int64
	storageOpts storage.Options

	// inRunFile is set for a line of a run command.
	inRunFile bool
}

// NewCopy creates Copy from cli.Context.
// checkOwnTree refuses to move an object over one that is being moved too,
// which happens when the destination is below the source, as in
// mv "s3://bucket/dir/*" s3://bucket/dir/old/. The content of the other
// object would be lost if it were written over before it was moved.
func (c Copy) checkOwnTree(ctx context.Context, client storage.Storage, pattern, src, target *url.URL) error {
	// an object onto itself is refused when it is copied.
	if !pattern.IsRemote() || target.Bucket != pattern.Bucket || target.Path == src.Path || !pattern.Match(target.Path) {
		return nil
	}

	_, err := client.Stat(ctx, target)
	var notFound *storage.ErrGivenObjectNotFound
	switch {
	case errors.As(err, &notFound):
		return nil
	case err != nil:
		return fmt.Errorf("not moving %q: cannot tell whether %q exists: %w", src, target, err)
	default:
		return fmt.Errorf("not moving %q: %q exists and is one of the objects being moved", src, target)
	}
}

func NewCopy(c *cli.Context, deleteSource bool) (*Copy, error) {
	// the text is only needed when an error is printed, and building it
	// parses every flag of the command, which is expensive for a batch of
	// thousands of commands.
	fullCommand := sync.OnceValue(func() string { return commandFromContext(c) })

	src, err := url.New(c.Args().Get(0), url.WithVersion(c.String("version-id")),
		url.WithRaw(c.Bool("raw")))
	if err != nil {
		printError(fullCommand(), c.Command.Name, err)
		return nil, err
	}

	dst, err := url.New(c.Args().Get(1), url.WithRaw(c.Bool("raw")))
	if err != nil {
		printError(fullCommand(), c.Command.Name, err)
		return nil, err
	}

	var commandProgressBar progressbar.ProgressBar

	if c.Bool("show-progress") && !(src.Type == dst.Type) {
		commandProgressBar = progressbar.New()
	} else {
		commandProgressBar = &progressbar.NoOp{}
	}

	metadata, ok := c.Value("metadata").(MapValue)
	if !ok {
		err := errors.New("metadata flag is not a map")
		printError(fullCommand(), c.Command.Name, err)
		return nil, err
	}

	checksumAlgorithm, err := storage.ParseChecksumAlgorithm(c.String("checksum-algorithm"))
	if err != nil {
		printError(fullCommand(), c.Command.Name, err)
		return nil, err
	}

	return &Copy{
		src:          src,
		dst:          dst,
		op:           c.Command.Name,
		fullCommand:  fullCommand,
		deleteSource: deleteSource,
		// flags
		noClobber:             c.Bool("no-clobber"),
		ifSizeDiffer:          c.Bool("if-size-differ"),
		ifSourceNewer:         c.Bool("if-source-newer"),
		checksum:              c.Bool("checksum"),
		flatten:               c.Bool("flatten"),
		followSymlinks:        !c.Bool("no-follow-symlinks"),
		storageClass:          storage.StorageClass(c.String("storage-class")),
		concurrency:           c.Int("concurrency"),
		partSize:              c.Int64("part-size") * megabytes,
		encryptionMethod:      c.String("sse"),
		encryptionKeyID:       c.String("sse-kms-key-id"),
		acl:                   c.String("acl"),
		forceGlacierTransfer:  c.Bool("force-glacier-transfer"),
		ignoreGlacierWarnings: c.Bool("ignore-glacier-warnings"),
		exclude:               c.StringSlice("exclude"),
		include:               c.StringSlice("include"),
		cacheControl:          c.String("cache-control"),
		expires:               c.String("expires"),
		contentType:           c.String("content-type"),
		contentEncoding:       c.String("content-encoding"),
		contentDisposition:    c.String("content-disposition"),
		metadata:              metadata,
		metadataDirective:     c.String("metadata-directive"),
		checksumAlgorithm:     checksumAlgorithm,
		verify:                c.Bool("verify") || c.Bool("verify-strict"),
		verifyStrict:          c.Bool("verify-strict"),
		showProgress:          c.Bool("show-progress"),
		progressbar:           commandProgressBar,

		// region settings
		srcRegion: c.String("source-region"),
		dstRegion: c.String("destination-region"),

		storageOpts: NewStorageOpts(c),
		inRunFile:   inRunFile(c),
	}, nil
}

const fdlimitWarning = `
WARNING: s5cmd is hitting the max open file limit allowed by your OS. Either
increase the open file limit or try to decrease the number of workers with
'-numworkers' parameter.
`

// Run starts copying given source objects to destination.
func (c Copy) Run(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	// override source region if set
	if c.srcRegion != "" {
		c.storageOpts.SetRegion(c.srcRegion)
	}

	client, err := storage.NewClient(ctx, c.src, c.storageOpts)
	if err != nil {
		printError(c.fullCommand(), c.op, err)
		return err
	}

	// a copy for checkOwnTree, made before the listing starts: matching a
	// name writes to the URL, and the listing does that with c.src.
	pattern := c.src.Clone()

	objch, err := expandSource(ctx, client, c.followSymlinks, c.src)
	if err != nil {
		printError(c.fullCommand(), c.op, err)
		return err
	}

	c.progressbar.Start()
	defer c.progressbar.Finish()

	// a copy that writes into what it lists reads the whole listing first, so
	// that it cannot see its own output.
	if c.mayListOwnOutput() {
		printDebug(c.op, fmt.Errorf("the destination can be inside the source, reading the whole listing before copying"), c.src, c.dst)
		objch, err = readListing(ctx, objch, pattern)
		if err != nil {
			printError(c.fullCommand(), c.op, err)
			summaryFailed(0, err)
			return err
		}
	}
	waiter := parallel.NewWaiter()

	var (
		merrorWaiter  error
		merrorObjects error
		errDoneCh     = make(chan struct{})
	)

	go func() {
		defer close(errDoneCh)
		merrorWaiter = collectCopyErrors(c.fullCommand, c.op, waiter.Err(), cancel)
	}()

	isBatch := c.src.IsWildcard()
	if !isBatch && !c.src.IsRemote() {
		obj, err := client.Stat(ctx, c.src)
		if err != nil {
			printError(c.fullCommand(), c.op, err)
			return err
		}

		isBatch = obj != nil && obj.Type.IsDir()
	}

	c.excludePatterns, err = createRegexFromWildcard(c.exclude)
	if err != nil {
		printError(c.fullCommand(), c.op, err)
		return err
	}

	c.includePatterns, err = createRegexFromWildcard(c.include)
	if err != nil {
		printError(c.fullCommand(), c.op, err)
		return err
	}

	var targets *moveTargets
	if c.deleteSource && isBatch {
		targets = newMoveTargets(c.dst.Absolute(), c.storageOpts.DryRun)
	}

	for object := range objch {
		if errorpkg.IsCancelation(object.Err) || object.Type.IsDir() {
			continue
		}

		if !object.Type.IsRegular() {
			err := fmt.Errorf("object '%v' is not a regular file", object)
			merrorObjects = multierror.Append(merrorObjects, err)
			printError(c.fullCommand(), c.op, err)
			summaryFailed(object.Size, err)
			continue
		}

		if err := object.Err; err != nil {
			merrorObjects = multierror.Append(merrorObjects, err)
			printError(c.fullCommand(), c.op, err)
			summaryFailed(0, err)
			continue
		}

		if object.StorageClass.IsGlacier() && !c.forceGlacierTransfer {
			if !c.ignoreGlacierWarnings {
				err := fmt.Errorf("object '%v' is on Glacier storage", object)
				merrorObjects = multierror.Append(merrorObjects, err)
				printError(c.fullCommand(), c.op, err)
				summaryFailed(object.Size, err)
			} else {
				summarySkipped(object.Size)
			}
			continue
		}

		isExcluded, err := isObjectExcluded(object, c.excludePatterns, c.includePatterns, c.src.Prefix)
		if err != nil {
			printError(c.fullCommand(), c.op, err)
		}
		if isExcluded {
			continue
		}

		srcurl := object.URL
		var task parallel.Task

		if targets != nil {
			var err error
			if c.dst.IsRemote() {
				target := prepareRemoteDestination(srcurl, c.dst, c.flatten, isBatch)
				if err = targets.claimKey(srcurl, target); err == nil {
					err = c.checkOwnTree(ctx, client, pattern, srcurl, target)
				}
			} else {
				// the name prepareLocalDestination gives it.
				name := srcurl.Base()
				if !c.flatten {
					name = srcurl.Relative()
				}
				// claim looks up and may make the directories of the name,
				// so it is checked first.
				if _, err = c.dst.JoinInside(name); err == nil {
					err = targets.claim(srcurl, name)
				}
			}
			if err != nil {
				merrorObjects = multierror.Append(merrorObjects, err)
				printError(c.fullCommand(), c.op, err)
				summaryFailed(object.Size, err)
				continue
			}
		}

		if object.Size == 0 && !(srcurl.Type == c.dst.Type) {
			obj, err := client.Stat(ctx, srcurl)
			if err == nil {
				object.Size = obj.Size
			}
		}
		c.progressbar.AddTotalBytes(object.Size)
		c.progressbar.IncrementTotalObjects()

		switch {
		case srcurl.Type == c.dst.Type: // local->local or remote->remote
			if c.metadataDirective == "" {
				// default to COPY
				c.metadataDirective = metadataDirectiveCopy
				if c.src.IsRemote() && c.dst.IsRemote() {
					// default to REPLACE when copying between remote storages
					c.metadataDirective = metadataDirectiveReplace
				}
			}
			task = c.prepareCopyTask(ctx, srcurl, c.dst, isBatch, c.metadata, object.Size)
		case srcurl.IsRemote(): // remote->local
			if c.metadataDirective != "" {
				err := fmt.Errorf("metadata directive is not supported for download")
				merrorObjects = multierror.Append(merrorObjects, err)
				printError(c.fullCommand(), c.op, err)
				summaryFailed(object.Size, err)
				continue
			}
			task = c.prepareDownloadTask(ctx, srcurl, c.dst, isBatch)
		case c.dst.IsRemote(): // local->remote
			if c.metadataDirective != "" {
				err := fmt.Errorf("metadata directive is not supported for upload")
				merrorObjects = multierror.Append(merrorObjects, err)
				printError(c.fullCommand(), c.op, err)
				summaryFailed(object.Size, err)
				continue
			}
			task = c.prepareUploadTask(ctx, srcurl, c.dst, isBatch, c.metadata)
		default:
			err := fmt.Errorf("unexpected src-dst pair: %v -> %v", srcurl, c.dst)
			merrorObjects = multierror.Append(merrorObjects, err)
			printError(c.fullCommand(), c.op, err)
			summaryFailed(object.Size, err)
			continue
		}
		task = summaryTask(task, object.Size)
		if !parallel.RunContext(ctx, task, waiter) {
			break
		}
	}
	waiter.Wait()
	<-errDoneCh

	// an interrupted command has not succeeded, although no further work
	// was started and that reports nothing.
	return multierror.Append(merrorWaiter, merrorObjects, ctx.Err()).ErrorOrNil()
}

// collectCopyErrors prints and aggregates the errors of the copy tasks until
// errCh is closed. When a task hits the open file limit it prints a hint once
// and calls cancel, so queued work stops and Run can return normally instead of
// killing the process and skipping deferred cleanup.
func collectCopyErrors(fullCommand func() string, op string, errCh <-chan error, cancel context.CancelFunc) error {
	var merr error
	fdlimitWarned := false
	for err := range errCh {
		if strings.Contains(err.Error(), "too many open files") {
			if !fdlimitWarned {
				fdlimitWarned = true
				fmt.Println(strings.TrimSpace(fdlimitWarning))
			}
			cancel()
		}
		printError(fullCommand(), op, err)
		merr = multierror.Append(merr, err)
	}
	return merr
}

func (c Copy) prepareCopyTask(
	ctx context.Context,
	srcurl *url.URL,
	dsturl *url.URL,
	isBatch bool,
	metadata map[string]string,
	size int64,
) func() error {
	return func() error {
		dsturl = prepareRemoteDestination(srcurl, dsturl, c.flatten, isBatch)
		err := c.doCopy(ctx, srcurl, dsturl, metadata, size)
		if err != nil {
			return &errorpkg.Error{
				Op:  c.op,
				Src: srcurl,
				Dst: dsturl,
				Err: err,
			}
		}
		c.progressbar.IncrementCompletedObjects()
		return nil
	}
}

func (c Copy) prepareDownloadTask(
	ctx context.Context,
	srcurl *url.URL,
	dsturl *url.URL,
	isBatch bool,
) func() error {
	return func() error {
		dsturl, err := prepareLocalDestination(ctx, srcurl, dsturl, c.flatten, isBatch, c.storageOpts)
		if err != nil {
			return err
		}
		err = c.doDownload(ctx, srcurl, dsturl)
		if err != nil {
			return &errorpkg.Error{
				Op:  c.op,
				Src: srcurl,
				Dst: dsturl,
				Err: err,
			}
		}
		c.progressbar.IncrementCompletedObjects()
		return nil
	}
}

func (c Copy) prepareUploadTask(
	ctx context.Context,
	srcurl *url.URL,
	dsturl *url.URL,
	isBatch bool,
	metadata map[string]string,
) func() error {
	return func() error {
		dsturl = prepareRemoteDestination(srcurl, dsturl, c.flatten, isBatch)
		err := c.doUpload(ctx, srcurl, dsturl, metadata)
		if err != nil {
			return &errorpkg.Error{
				Op:  c.op,
				Src: srcurl,
				Dst: dsturl,
				Err: err,
			}
		}
		c.progressbar.IncrementCompletedObjects()
		return nil
	}
}

// doDownload is used to fetch a remote object and save as a local object.
// dstStorageOpts returns the storage options for talking to the destination:
// the common options, with the region replaced by --destination-region when
// that flag is set.
func (c Copy) dstStorageOpts() storage.Options {
	opts := c.storageOpts
	if c.dstRegion != "" {
		opts.SetRegion(c.dstRegion)
	}
	return opts
}

func (c Copy) doDownload(ctx context.Context, srcurl *url.URL, dsturl *url.URL) error {
	srcClient, err := storage.NewRemoteClient(ctx, srcurl, c.storageOpts)
	if err != nil {
		return err
	}

	dstClient := storage.NewLocalClient(c.storageOpts)

	err = c.shouldOverride(ctx, srcurl, dsturl)
	if err != nil {
		if errorpkg.IsWarning(err) {
			printDebug(c.op, err, srcurl, dsturl)
			return nil
		}
		return err
	}

	dstPath := filepath.Dir(dsturl.Absolute())
	dstFile := filepath.Base(dsturl.Absolute())
	file, err := dstClient.CreateTemp(dstPath, dstFile)
	if err != nil {
		return err
	}

	writer := newCountingReaderWriter(file, c.progressbar)
	size, err := srcClient.Get(ctx, srcurl, writer, c.concurrency, c.partSize)
	file.Close()

	if err != nil {
		dErr := dstClient.Delete(ctx, &url.URL{Path: file.Name(), Type: dsturl.Type})
		if dErr != nil {
			printDebug(c.op, dErr, srcurl, dsturl)
		}
		return err
	}

	if c.verify && !c.storageOpts.DryRun {
		if err := c.verifyDownload(ctx, srcClient, srcurl, dsturl, file.Name()); err != nil {
			// do not leave a bad file behind, and do not delete the source.
			if dErr := dstClient.Delete(ctx, &url.URL{Path: file.Name(), Type: dsturl.Type}); dErr != nil {
				printDebug(c.op, dErr, srcurl, dsturl)
			}
			return err
		}
	}

	// the file is in place before the source is deleted: if the rename
	// fails, the object is still the only good copy.
	rename := func() error { return dstClient.Rename(file, dsturl.Absolute()) }
	if c.storageOpts.DryRun {
		err = rename()
	} else {
		err = placeDownload(srcurl, dsturl.Absolute(), c.deleteSource, rename)
	}
	if err != nil {
		if dErr := dstClient.Delete(ctx, &url.URL{Path: file.Name(), Type: dsturl.Type}); dErr != nil {
			printDebug(c.op, dErr, srcurl, dsturl)
		}
		return err
	}

	if c.deleteSource {
		if err := srcClient.Delete(ctx, srcurl); err != nil {
			return err
		}
	}

	summaryCopied(size)

	if !c.showProgress {
		msg := log.InfoMessage{
			Operation:   c.op,
			Source:      srcurl,
			Destination: dsturl,
			Object: &storage.Object{
				Size: size,
			},
		}
		log.Info(msg)
	}

	return nil
}

// verifyDownload compares the downloaded file at path with the checksum or
// the ETag of the remote object. It returns an error if they differ. If the
// object does not report anything that can be compared, it prints a warning
// and returns nil, because that is not evidence of a bad download. With
// --verify-strict that case is an error too.
func (c Copy) verifyDownload(ctx context.Context, client storage.IntegrityProvider, srcurl, dsturl *url.URL, path string) error {
	cmp, err := storage.CompareFile(ctx, client, srcurl, path, storage.CompareOptions{
		PartSizes: []int64{c.partSize},
	})
	if err != nil {
		return fmt.Errorf("verify: %w", err)
	}

	switch cmp.Result {
	case storage.CompareEqual:
		printDebug(c.op, fmt.Errorf("verified with %s", cmp.Method), srcurl, dsturl)
		return nil
	case storage.CompareDifferent:
		return fmt.Errorf("verify failed, %s: %s", cmp.Method, cmp.Detail)
	}

	if c.verifyStrict {
		return fmt.Errorf("verify failed, cannot verify the download: %s", cmp.Detail)
	}

	printWarning(fmt.Sprintf("%v %v %v", c.op, srcurl, dsturl), c.op,
		fmt.Sprintf("cannot verify the download: %s", cmp.Detail))
	return nil
}

func (c Copy) doUpload(ctx context.Context, srcurl *url.URL, dsturl *url.URL, extradata map[string]string) error {
	srcClient := storage.NewLocalClient(c.storageOpts)

	file, err := srcClient.Open(srcurl.Absolute())
	if err != nil {
		return err
	}
	defer file.Close()

	err = c.shouldOverride(ctx, srcurl, dsturl)
	if err != nil {
		if errorpkg.IsWarning(err) {
			printDebug(c.op, err, srcurl, dsturl)
			return nil
		}
		return err
	}

	dstClient, err := storage.NewRemoteClient(ctx, dsturl, c.dstStorageOpts())
	if err != nil {
		return err
	}

	metadata := storage.Metadata{
		UserDefined:        extradata,
		ACL:                c.acl,
		CacheControl:       c.cacheControl,
		Expires:            c.expires,
		StorageClass:       string(c.storageClass),
		ContentEncoding:    c.contentEncoding,
		ContentDisposition: c.contentDisposition,
		EncryptionMethod:   c.encryptionMethod,
		EncryptionKeyID:    c.encryptionKeyID,
		ChecksumAlgorithm:  string(c.checksumAlgorithm),
	}

	if c.contentType != "" {
		metadata.ContentType = c.contentType
	} else {
		metadata.ContentType = guessContentType(file)
	}

	reader := newCountingReaderWriter(file, c.progressbar)
	err = dstClient.Put(ctx, reader, dsturl, metadata, c.concurrency, c.partSize)

	if err != nil {
		return err
	}

	obj, err := srcClient.Stat(ctx, srcurl)
	if err != nil {
		return err
	}

	if c.deleteSource {
		// close the file before deleting
		file.Close()
		if err := srcClient.Delete(ctx, srcurl); err != nil {
			return err
		}
	}

	summaryCopied(obj.Size)

	if !c.showProgress {
		msg := log.InfoMessage{
			Operation:   c.op,
			Source:      srcurl,
			Destination: dsturl,
			Object: &storage.Object{
				Size:         obj.Size,
				StorageClass: c.storageClass,
			},
		}
		log.Info(msg)
	}

	return nil
}

func (c Copy) doCopy(ctx context.Context, srcurl, dsturl *url.URL, extradata map[string]string, size int64) error {
	// a move onto itself would end with the only copy deleted.
	if c.deleteSource {
		if err := c.checkNotSelfMove(ctx, srcurl, dsturl); err != nil {
			return err
		}
	}

	dstClient, err := storage.NewClient(ctx, dsturl, c.dstStorageOpts())
	if err != nil {
		return err
	}

	metadata := storage.Metadata{
		UserDefined:        extradata,
		ACL:                c.acl,
		CacheControl:       c.cacheControl,
		Expires:            c.expires,
		StorageClass:       string(c.storageClass),
		ContentType:        c.contentType,
		ContentEncoding:    c.contentEncoding,
		ContentDisposition: c.contentDisposition,
		EncryptionMethod:   c.encryptionMethod,
		EncryptionKeyID:    c.encryptionKeyID,
		Directive:          c.metadataDirective,
	}

	err = c.shouldOverride(ctx, srcurl, dsturl)
	if err != nil {
		if errorpkg.IsWarning(err) {
			printDebug(c.op, err, srcurl, dsturl)
			return nil
		}
		return err
	}

	if size == 0 && activeSummary.Load() != nil {
		// objects given by name are not listed, so their size is unknown.
		if srcClient, err := storage.NewRemoteClient(ctx, srcurl, c.storageOpts); err == nil {
			if obj, err := srcClient.Stat(ctx, srcurl); err == nil {
				size = obj.Size
			}
		}
	}

	err = dstClient.Copy(ctx, srcurl, dsturl, metadata)
	if err != nil {
		return err
	}

	if c.deleteSource {
		srcClient, err := storage.NewClient(ctx, srcurl, c.storageOpts)
		if err != nil {
			return err
		}
		if err := srcClient.Delete(ctx, srcurl); err != nil {
			return err
		}
	}

	summaryCopied(size)

	msg := log.InfoMessage{
		Operation:   c.op,
		Source:      srcurl,
		Destination: dsturl,
		Object: &storage.Object{
			URL:          dsturl,
			StorageClass: c.storageClass,
		},
	}
	log.Info(msg)

	return nil
}

var errMoveOntoItself = errors.New("cannot move an object onto itself, deleting the source would delete the object")

// mv deletes the current object, not the version it copied.
var errMoveVersion = errors.New("mv does not accept --version-id, because it would copy one version and delete another: " +
	"use \"cp --version-id ID SOURCE DESTINATION\", then \"rm --version-id ID SOURCE\", which deletes that version for good")

// checkNotSelfMove returns an error if the source and the destination of a
// move are the same object.
func (c Copy) checkNotSelfMove(ctx context.Context, srcurl, dsturl *url.URL) error {
	if !srcurl.IsRemote() || !dsturl.IsRemote() {
		return nil
	}
	sameBucket := srcurl.Bucket == dsturl.Bucket
	if sameBucket && srcurl.Path == dsturl.Path {
		return errMoveOntoItself
	}

	// Some services treat different spellings of a key, or an access point
	// alias and its bucket, as the same object. AWS treats different keys as
	// different objects, so ask the service in the doubtful cases.
	alias := isBucketAlias(srcurl.Bucket) || isBucketAlias(dsturl.Bucket)
	if (!sameBucket && !alias) || foldKey(srcurl.Path) != foldKey(dsturl.Path) {
		return nil
	}

	dstClient, err := storage.NewRemoteClient(ctx, dsturl, c.dstStorageOpts())
	if err != nil {
		return err
	}
	dstObj, err := statObject(ctx, dsturl, dstClient)
	if err != nil || dstObj == nil {
		return err
	}
	srcClient, err := storage.NewRemoteClient(ctx, srcurl, c.storageOpts)
	if err != nil {
		return err
	}
	srcObj, err := srcClient.Stat(ctx, srcurl)
	if err != nil {
		return err
	}

	if srcObj.Etag == dstObj.Etag && srcObj.Size == dstObj.Size &&
		srcObj.ModTime != nil && dstObj.ModTime != nil && srcObj.ModTime.Equal(*dstObj.ModTime) {
		return errMoveOntoItself
	}
	return nil
}

func isBucketAlias(bucket string) bool {
	return strings.HasSuffix(bucket, "-s3alias") || strings.HasSuffix(bucket, "--ol-s3")
}

// foldKey removes the differences between keys that a service might ignore.
func foldKey(key string) string {
	return strings.ToLower(path.Clean("/" + key))
}

// shouldOverride function checks if the destination should be overridden if
// the source-destination pair and given copy flags conform to the
// override criteria. For example; "cp -n -s <src> <dst>" should not override
// the <dst> if <src> and <dst> filenames are the same, except if the size
// differs.
func (c Copy) shouldOverride(ctx context.Context, srcurl *url.URL, dsturl *url.URL) error {
	// if not asked to override, ignore.
	if !c.noClobber && !c.ifSizeDiffer && !c.ifSourceNewer && !c.checksum {
		return nil
	}

	srcClient, err := storage.NewClient(ctx, srcurl, c.storageOpts)
	if err != nil {
		return err
	}

	srcObj, err := statObject(ctx, srcurl, srcClient)
	if err != nil {
		return err
	}

	dstClient, err := storage.NewClient(ctx, dsturl, c.dstStorageOpts())
	if err != nil {
		return err
	}

	dstObj, err := statObject(ctx, dsturl, dstClient)
	if err != nil {
		return err
	}

	// if destination not exists, no conditions apply.
	if dstObj == nil {
		return nil
	}

	var stickyErr error
	if c.noClobber {
		stickyErr = errorpkg.ErrObjectExists
	}

	if c.ifSizeDiffer {
		if srcObj.Size == dstObj.Size {
			stickyErr = errorpkg.ErrObjectSizesMatch
		} else {
			stickyErr = nil
		}
	}

	if c.ifSourceNewer {
		if srcObj.ModTime == nil || dstObj.ModTime == nil {
			// can't tell which one is newer, so don't overwrite.
			stickyErr = errorpkg.ErrObjectModTimeUnknown
		} else if isSourceNewer(srcObj, dstObj) {
			stickyErr = nil
		} else {
			stickyErr = errorpkg.ErrObjectIsNewer
		}
	}

	// --no-clobber is the safe choice, it wins over --checksum.
	if c.checksum && !c.noClobber {
		same, err := c.sameContent(ctx, srcurl, dsturl, srcObj, dstObj)
		if err != nil {
			return err
		}
		if same {
			stickyErr = errorpkg.ErrObjectChecksumsMatch
		} else {
			stickyErr = nil
		}
	}

	if errorpkg.IsWarning(stickyErr) {
		summarySkipped(srcObj.Size)
	}
	return stickyErr
}

// sameContent reports whether source and destination have the same content,
// for --checksum. Different sizes are different without reading anything.
// Otherwise the local file is hashed, or the checksums of the two objects are
// compared, and this runs in the worker that copies the object, so files are
// hashed in parallel.
//
// When the object does not report anything that can be compared (see
// storage.CompareFile), it falls back to the size and modification time
// comparison that sync does by default: the object is the same when it has the
// same size and the source is not newer.
func (c Copy) sameContent(ctx context.Context, srcurl, dsturl *url.URL, srcObj, dstObj *storage.Object) (bool, error) {
	if srcObj.Size != dstObj.Size {
		return false, nil
	}

	cmp, err := c.compareContent(ctx, srcurl, dsturl)
	if err != nil {
		return false, err
	}

	same, msg := contentVerdict(cmp, srcObj, dstObj)
	printDebug(c.op, errors.New(msg), srcurl, dsturl)
	return same, nil
}

// contentVerdict turns the result of a content comparison into a decision,
// and a message for the debug log. An unknown result is decided like the
// default sync strategy does: same when the sizes match and the source is not
// newer.
func contentVerdict(cmp storage.Comparison, srcObj, dstObj *storage.Object) (bool, string) {
	switch cmp.Result {
	case storage.CompareEqual:
		return true, fmt.Sprintf("content is the same, compared with %s", cmp.Method)
	case storage.CompareDifferent:
		return false, fmt.Sprintf("content differs, compared with %s: %s", cmp.Method, cmp.Detail)
	}

	same := srcObj.Size == dstObj.Size && !isSourceNewer(srcObj, dstObj)
	return same, fmt.Sprintf("cannot compare the content (%s), using size and modification time", cmp.Detail)
}

func (c Copy) compareContent(ctx context.Context, srcurl, dsturl *url.URL) (storage.Comparison, error) {
	// a wrong "different" only copies the object again.
	opts := storage.CompareOptions{PartSizes: []int64{c.partSize}, AssumeLayout: true}

	switch {
	case !srcurl.IsRemote() && dsturl.IsRemote():
		dstClient, err := storage.NewRemoteClient(ctx, dsturl, c.dstStorageOpts())
		if err != nil {
			return storage.Comparison{}, err
		}
		return storage.CompareFile(ctx, dstClient, dsturl, srcurl.Absolute(), opts)
	case srcurl.IsRemote() && !dsturl.IsRemote():
		srcClient, err := storage.NewRemoteClient(ctx, srcurl, c.storageOpts)
		if err != nil {
			return storage.Comparison{}, err
		}
		return storage.CompareFile(ctx, srcClient, srcurl, dsturl.Absolute(), opts)
	case srcurl.IsRemote() && dsturl.IsRemote():
		srcClient, err := storage.NewRemoteClient(ctx, srcurl, c.storageOpts)
		if err != nil {
			return storage.Comparison{}, err
		}
		dstClient, err := storage.NewRemoteClient(ctx, dsturl, c.dstStorageOpts())
		if err != nil {
			return storage.Comparison{}, err
		}
		return storage.CompareObjects(ctx, srcClient, srcurl, dstClient, dsturl)
	}
	return storage.Comparison{Detail: "local to local is not supported"}, nil
}

// isSourceNewer reports whether srcObj was modified after dstObj. If either
// modification time is unavailable it reports false, so --if-source-newer
// never overwrites on a guess.
func isSourceNewer(srcObj, dstObj *storage.Object) bool {
	srcMod, dstMod := srcObj.ModTime, dstObj.ModTime
	if srcMod == nil || dstMod == nil {
		return false
	}
	return srcMod.After(*dstMod)
}

// prepareRemoteDestination will return a new destination URL for
// remote->remote and local->remote copy operations.
func prepareRemoteDestination(
	srcurl *url.URL,
	dsturl *url.URL,
	flatten bool,
	isBatch bool,
) *url.URL {
	objname := srcurl.Base()
	if isBatch && !flatten {
		objname = srcurl.Relative()
	}

	if dsturl.IsPrefix() || dsturl.IsBucket() {
		dsturl = dsturl.Join(objname)
	}
	return dsturl
}

// prepareDownloadDestination will return a new destination URL for
// remote->local copy operations.
func prepareLocalDestination(
	ctx context.Context,
	srcurl *url.URL,
	dsturl *url.URL,
	flatten bool,
	isBatch bool,
	storageOpts storage.Options,
) (*url.URL, error) {
	objname := srcurl.Base()
	if isBatch && !flatten {
		objname = srcurl.Relative()
	}

	client := storage.NewLocalClient(storageOpts)

	if isBatch {
		err := client.MkdirAll(dsturl.Absolute())
		if err != nil {
			return nil, err
		}
	}

	obj, err := client.Stat(ctx, dsturl)
	if err != nil {
		var objNotFound *storage.ErrGivenObjectNotFound
		if !errors.As(err, &objNotFound) {
			return nil, err
		}
	}

	if isBatch && !flatten {
		// do not reuse err here, it still holds the Stat result below.
		joined, jerr := dsturl.JoinInside(objname)
		if jerr != nil {
			return nil, jerr
		}
		dsturl = joined
		if err := client.MkdirAll(dsturl.Dir()); err != nil {
			return nil, err
		}
	}
	var objNotFound *storage.ErrGivenObjectNotFound
	if errors.As(err, &objNotFound) {
		err := client.MkdirAll(dsturl.Dir())
		if err != nil {
			return nil, err
		}
		if strings.HasSuffix(dsturl.Absolute(), "/") {
			joined, jerr := dsturl.JoinInside(objname)
			if jerr != nil {
				return nil, jerr
			}
			dsturl = joined
		}
	} else {
		if obj.Type.IsDir() {
			joined, jerr := obj.URL.JoinInside(objname)
			if jerr != nil {
				return nil, jerr
			}
			dsturl = joined
		}
	}

	return dsturl, nil
}

// statObject checks if the object from given url exists. If no object is
// found, error and returning object would be nil.
func statObject(ctx context.Context, url *url.URL, client storage.Storage) (*storage.Object, error) {
	obj, err := client.Stat(ctx, url)
	var objNotFound *storage.ErrGivenObjectNotFound
	if errors.As(err, &objNotFound) {
		return nil, nil
	}

	return obj, err
}

// checkNotEmpty refuses empty arguments. They are unset variables, and an
// empty name is read as "/" in some places and as the current directory in
// others.
func checkNotEmpty(args ...string) error {
	for _, arg := range args {
		if arg == "" {
			return fmt.Errorf("source and destination arguments must not be empty")
		}
	}
	return nil
}

func validateCopyCommand(c *cli.Context) error {
	if c.Args().Len() != 2 {
		return fmt.Errorf("expected source and destination arguments")
	}

	if c.Command.Name == "mv" && c.String("version-id") != "" {
		return errMoveVersion
	}

	if err := validateSummaryPath(c); err != nil {
		return err
	}

	ctx := c.Context
	src := c.Args().Get(0)
	dst := c.Args().Get(1)

	if err := checkNotEmpty(src, dst); err != nil {
		return err
	}

	srcurl, err := url.New(src, url.WithVersion(c.String("version-id")),
		url.WithRaw(c.Bool("raw")))
	if err != nil {
		return err
	}

	dsturl, err := url.New(dst, url.WithRaw(c.Bool("raw")))
	if err != nil {
		return err
	}

	// wildcard destination doesn't mean anything
	if dsturl.IsWildcard() {
		return fmt.Errorf("target %q can not contain glob characters", dst)
	}

	// we don't operate on S3 prefixes for copy and delete operations.
	if srcurl.IsBucket() || srcurl.IsPrefix() {
		return fmt.Errorf("source argument must contain wildcard character")
	}

	// 'cp dir/* s3://bucket/prefix': expect a trailing slash to avoid any
	// surprises.
	if srcurl.IsWildcard() && dsturl.IsRemote() && !dsturl.IsPrefix() && !dsturl.IsBucket() {
		return fmt.Errorf("target %q must be a bucket or a prefix", dsturl)
	}

	if err := checkVersinoningURLRemote(srcurl); err != nil {
		return err
	}

	if err := validateChecksumAlgorithm(c, srcurl, dsturl); err != nil {
		return err
	}

	if c.Bool("checksum") && c.Bool("size-only") {
		return fmt.Errorf("--checksum and --size-only cannot be used together")
	}

	if (c.Bool("verify") || c.Bool("verify-strict")) && (!srcurl.IsRemote() || dsturl.IsRemote()) {
		return fmt.Errorf("--verify and --verify-strict only apply to downloads (remote source, local destination)")
	}

	if err := checkVersioningWithGoogleEndpoint(c); err != nil {
		return err
	}

	switch {
	case srcurl.Type == dsturl.Type:
		return validateCopy(srcurl, dsturl)
	case dsturl.IsRemote():
		return validateUpload(ctx, srcurl, dsturl, NewStorageOpts(c))
	default:
		return nil
	}
}

// validateChecksumAlgorithm checks the value of --checksum-algorithm and that
// the command uploads. Downloads and server side copies do not send data from
// this host, so there is nothing to protect and the flag would do nothing.
func validateChecksumAlgorithm(c *cli.Context, srcurl, dsturl *url.URL) error {
	if c.String("checksum-algorithm") == "" {
		return nil
	}
	if _, err := storage.ParseChecksumAlgorithm(c.String("checksum-algorithm")); err != nil {
		return err
	}
	if srcurl.IsRemote() || !dsturl.IsRemote() {
		return fmt.Errorf("--checksum-algorithm only applies to uploads (local source, remote destination)")
	}
	return nil
}

func validateCopy(srcurl, dsturl *url.URL) error {
	if srcurl.IsRemote() || dsturl.IsRemote() {
		return nil
	}

	// we don't support local->local copies
	return fmt.Errorf("local->local copy operations are not permitted")
}

func validateUpload(ctx context.Context, srcurl, dsturl *url.URL, storageOpts storage.Options) error {
	srcclient := storage.NewLocalClient(storageOpts)

	if srcurl.IsWildcard() {
		return nil
	}

	obj, err := srcclient.Stat(ctx, srcurl)
	if err != nil {
		return err
	}

	// 'cp dir/ s3://bucket/prefix-without-slash': expect a trailing slash to
	// avoid any surprises.
	if obj.Type.IsDir() && !dsturl.IsBucket() && !dsturl.IsPrefix() {
		return fmt.Errorf("target %q must be a bucket or a prefix", dsturl)
	}

	return nil
}

// guessContentType gets content type of the file.
func guessContentType(file *os.File) string {
	contentType := mime.TypeByExtension(filepath.Ext(file.Name()))
	if contentType == "" {
		defer file.Seek(0, io.SeekStart)

		const bufsize = 512
		buf, err := io.ReadAll(io.LimitReader(file, bufsize))
		if err != nil {
			return ""
		}

		return http.DetectContentType(buf)
	}
	return contentType
}

type countingReaderWriter struct {
	pb      progressbar.ProgressBar
	fp      *os.File
	signMap map[int64]struct{}
	mu      sync.Mutex
}

func newCountingReaderWriter(file *os.File, pb progressbar.ProgressBar) *countingReaderWriter {
	return &countingReaderWriter{
		pb:      pb,
		fp:      file,
		signMap: map[int64]struct{}{},
	}
}

func (r *countingReaderWriter) WriteAt(p []byte, off int64) (int, error) {
	n, err := r.fp.WriteAt(p, off)
	r.pb.AddCompletedBytes(int64(n))
	return n, err
}

func (r *countingReaderWriter) Read(p []byte) (int, error) {
	n, err := r.fp.Read(p)
	r.pb.AddCompletedBytes(int64(n))
	return n, err
}

func (r *countingReaderWriter) ReadAt(p []byte, off int64) (int, error) {
	n, err := r.fp.ReadAt(p, off)
	r.mu.Lock()
	// Ignore the first signature call
	if _, ok := r.signMap[off]; ok {
		// Got the length have read (or means has uploaded)
		r.pb.AddCompletedBytes(int64(n))
	} else {
		r.signMap[off] = struct{}{}
	}
	r.mu.Unlock()
	return n, err
}

// ReadAtNoProgress reads like ReadAt but does not count the bytes as
// transferred. It is used to hash the data before it is uploaded.
func (r *countingReaderWriter) ReadAtNoProgress(p []byte, off int64) (int, error) {
	return r.fp.ReadAt(p, off)
}

func (r *countingReaderWriter) Seek(offset int64, whence int) (int64, error) {
	return r.fp.Seek(offset, whence)
}
