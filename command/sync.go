package command

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/aws/aws-sdk-go/aws/awserr"
	"github.com/hashicorp/go-multierror"
	"github.com/lanrat/extsort"
	"github.com/urfave/cli/v2"

	errorpkg "github.com/peak/s5cmd/v2/error"
	"github.com/peak/s5cmd/v2/log"
	"github.com/peak/s5cmd/v2/log/stat"
	"github.com/peak/s5cmd/v2/storage"
	"github.com/peak/s5cmd/v2/storage/url"
)

const (
	extsortChannelBufferSize = 1_000
	extsortChunkSize         = 100_000

	// deleteBatchSize is the number of objects in one generated rm command.
	deleteBatchSize = 1000
)

var syncHelpTemplate = `Name:
	{{.HelpName}} - {{.Usage}}

Usage:
	{{.HelpName}} [options] source destination

Options:
	{{range .VisibleFlags}}{{.}}
	{{end}}
Examples:
	01. Sync local folder to s3 bucket
		 > s5cmd {{.HelpName}} folder/ s3://bucket/

	02. Sync S3 bucket to local folder
		 > s5cmd {{.HelpName}} "s3://bucket/*" folder/

	03. Sync S3 bucket objects under prefix to S3 bucket.
		 > s5cmd {{.HelpName}} "s3://sourcebucket/prefix/*" s3://destbucket/

	04. Sync local folder to S3 but delete the files that S3 bucket has but local does not have.
		 > s5cmd {{.HelpName}} --delete folder/ s3://bucket/

	05. Sync S3 bucket to local folder but use size as only comparison criteria.
		 > s5cmd {{.HelpName}} --size-only "s3://bucket/*" folder/

	06. Sync S3 bucket to local folder and compare the content of files that have the same size.
		 > s5cmd {{.HelpName}} --checksum "s3://bucket/*" folder/

	07. Sync a file to S3 bucket
		 > s5cmd {{.HelpName}} myfile.gz s3://bucket/

	08. Sync matching S3 objects to another bucket
		 > s5cmd {{.HelpName}} "s3://bucket/*.gz" s3://target-bucket/prefix/

	09. Perform KMS Server Side Encryption of the object(s) at the destination
		 > s5cmd {{.HelpName}} --sse aws:kms s3://bucket/object s3://target-bucket/prefix/object

	10. Perform KMS-SSE of the object(s) at the destination using customer managed Customer Master Key (CMK) key id
		 > s5cmd {{.HelpName}} --sse aws:kms --sse-kms-key-id <your-kms-key-id> s3://bucket/object s3://target-bucket/prefix/object

	11. Sync all files to S3 bucket but exclude the ones with txt and gz extension
		 > s5cmd {{.HelpName}} --exclude "*.txt" --exclude "*.gz" dir/ s3://bucket

	12. Sync all files to S3 bucket but include the only ones with txt and gz extension
		 > s5cmd {{.HelpName}} --include "*.txt" --include "*.gz" dir/ s3://bucket
`

func NewSyncCommandFlags() []cli.Flag {
	syncFlags := []cli.Flag{
		&cli.BoolFlag{
			Name:  "delete",
			Usage: "delete objects in destination but not in source",
		},
		&cli.BoolFlag{
			Name:  "size-only",
			Usage: "make size of object only criteria to decide whether an object should be synced",
		},
		&cli.BoolFlag{
			Name:  "checksum",
			Usage: "compare the content (checksum or ETag) of objects that have the same size, instead of their modification time; reads every such local file",
		},
		&cli.BoolFlag{
			Name:  "exit-on-error",
			Usage: "stops the sync process if an error is received",
		},
	}
	sharedFlags := NewSharedFlags()
	return append(syncFlags, sharedFlags...)
}

func NewSyncCommand() *cli.Command {
	cmd := &cli.Command{
		Name:               "sync",
		HelpName:           "sync",
		Usage:              "sync objects",
		Flags:              NewSyncCommandFlags(),
		CustomHelpTemplate: syncHelpTemplate,
		Before: func(c *cli.Context) error {
			// sync command share same validation method as copy command
			err := validateCopyCommand(c)
			if err != nil {
				printError(commandFromContext(c), c.Command.Name, err)
			}
			return err
		},
		Action: func(c *cli.Context) (err error) {
			defer stat.Collect(c.Command.FullName(), &err)()
			defer startSummary(c, &err)()

			return NewSync(c).Run(c)
		},
	}

	cmd.BashComplete = getBashCompleteFn(cmd, false, false)
	return cmd
}

// syncErrors collects the errors that sync reports while it lists and plans
// the work, so that they are reflected in the exit status. Errors from the
// generated cp and rm commands are collected separately by the run loop.
type syncErrors struct {
	mu   sync.Mutex
	errs *multierror.Error
	// destination is set when listing the destination failed.
	destination bool
}

func (e *syncErrors) add(err error) {
	if err == nil || errorpkg.IsCancelation(err) {
		return
	}
	summaryFailed(0, err)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.errs = multierror.Append(e.errs, err)
}

// addDestination records an error from listing the destination.
func (e *syncErrors) addDestination(err error) {
	e.add(err)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.destination = true
}

// destinationIncomplete reports whether listing the destination failed.
func (e *syncErrors) destinationIncomplete() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.destination
}

// incomplete reports whether any recorded error means the listing may have
// missed objects. Finding no object at all is not one of them: syncing from
// an empty source is a valid request.
func (e *syncErrors) incomplete() bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.errs == nil {
		return false
	}
	for _, err := range e.errs.Errors {
		if err != storage.ErrNoObjectFound {
			return true
		}
	}
	return false
}

func (e *syncErrors) err() error {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.errs.ErrorOrNil()
}

type ObjectPair struct {
	src, dst *storage.Object
}

// sourceState records what the source listing held besides the objects that
// are compared. --delete needs it to tell a stale destination object from
// one whose source was left out.
type sourceState struct {
	// objects is the number of source objects that were listed.
	objects atomic.Int64

	mu sync.Mutex
	// skippedLinks are the relative names of the local symlinks that were
	// left out because of --no-follow-symlinks.
	skippedLinks map[string]struct{}
}

func (s *sourceState) addSkippedLink(u *url.URL) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.skippedLinks == nil {
		s.skippedLinks = map[string]struct{}{}
	}
	s.skippedLinks[filepath.ToSlash(u.Relative())] = struct{}{}
}

// coveredBySkippedLink reports whether name, a path relative to the
// destination, is a skipped symlink or is below one.
func (s *sourceState) coveredBySkippedLink(name string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.skippedLinks) == 0 {
		return false
	}
	for ; name != "." && name != "/"; name = path.Dir(name) {
		if _, ok := s.skippedLinks[name]; ok {
			return true
		}
	}
	return false
}

// foldName maps names that differ only in case to the same string. Going
// through upper case first also brings together letters that lower case alone
// keeps apart, such as the long s and "s", or the two forms of sigma.
func foldName(name string) string {
	// changing case would turn every byte that is not UTF-8 into the same
	// character, and two different names into one.
	return strings.ToLower(strings.ToUpper(name))
}

// sortObject is a storage.Object on its way through the external sort, which
// does not keep the storage class. planRun needs it to recognize Glacier
// objects.
type sortObject struct {
	storage.Object
}

// ToBytes puts the length of the storage class and the class itself in front
// of the encoded object.
func (o sortObject) ToBytes() []byte {
	data := append([]byte{byte(len(o.StorageClass))}, o.StorageClass...)
	return append(data, o.Object.ToBytes()...)
}

func sortObjectFromBytes(data []byte) extsort.SortType {
	n := int(data[0]) + 1
	o := storage.FromBytes(data[n:]).(storage.Object)
	o.StorageClass = storage.StorageClass(data[1:n])
	return sortObject{o}
}

func sortObjectLess(a, b extsort.SortType) bool {
	return storage.Less(a.(sortObject).Object, b.(sortObject).Object)
}

// Sync holds sync operation flags and states.
type Sync struct {
	src         string
	dst         string
	op          string
	fullCommand string

	// flags
	delete      bool
	sizeOnly    bool
	checksum    bool
	exitOnError bool
	exclude     []string
	include     []string

	forceGlacierTransfer  bool
	ignoreGlacierWarnings bool

	// patterns
	excludePatterns []*regexp.Regexp
	includePatterns []*regexp.Regexp

	// s3 options
	storageOpts storage.Options

	followSymlinks bool
	storageClass   storage.StorageClass
	raw            bool

	srcRegion string
	dstRegion string

	// listErrs holds the errors printed while listing and planning.
	listErrs *syncErrors

	// source describes what the source listing held.
	source *sourceState

	// sourceRoot is what the names of the source objects start with when the
	// source is a local directory written without a trailing slash: the name
	// of that directory. It is not part of what --exclude/--include match.
	sourceRoot string
}

// NewSync creates Sync from cli.Context
func NewSync(c *cli.Context) Sync {
	return Sync{
		src:         c.Args().Get(0),
		dst:         c.Args().Get(1),
		op:          c.Command.Name,
		fullCommand: commandFromContext(c),

		// flags
		delete:      c.Bool("delete"),
		sizeOnly:    c.Bool("size-only"),
		checksum:    c.Bool("checksum"),
		exitOnError: c.Bool("exit-on-error"),
		exclude:     c.StringSlice("exclude"),
		include:     c.StringSlice("include"),

		forceGlacierTransfer:  c.Bool("force-glacier-transfer"),
		ignoreGlacierWarnings: c.Bool("ignore-glacier-warnings"),

		// flags
		followSymlinks: !c.Bool("no-follow-symlinks"),
		storageClass:   storage.StorageClass(c.String("storage-class")),
		raw:            c.Bool("raw"),
		// region settings
		srcRegion:   c.String("source-region"),
		dstRegion:   c.String("destination-region"),
		storageOpts: NewStorageOpts(c),
	}
}

// srcStorageOpts returns the storage options for talking to the source: the
// common options, with the region set to --source-region when that flag is
// set. It mirrors what cp does for the objects it copies.
func (s Sync) srcStorageOpts() storage.Options {
	opts := s.storageOpts
	if s.srcRegion != "" {
		opts.SetRegion(s.srcRegion)
	}
	return opts
}

// dstStorageOpts returns the storage options for talking to the destination.
// Like Copy.dstStorageOpts, it starts from the source options and replaces
// the region with --destination-region when that flag is set.
func (s Sync) dstStorageOpts() storage.Options {
	return Copy{storageOpts: s.srcStorageOpts(), dstRegion: s.dstRegion}.dstStorageOpts()
}

// Run compares files, plans necessary s5cmd commands to execute
// and executes them in order to sync source to destination.
func (s Sync) Run(c *cli.Context) error {
	srcurl, err := url.New(s.src, url.WithRaw(s.raw))
	if err != nil {
		return err
	}

	dsturl, err := url.New(s.dst, url.WithRaw(s.raw))
	if err != nil {
		return err
	}

	s.excludePatterns, err = createRegexFromWildcard(s.exclude)
	if err != nil {
		printError(s.fullCommand, s.op, err)
		return err
	}

	s.includePatterns, err = createRegexFromWildcard(s.include)
	if err != nil {
		printError(s.fullCommand, s.op, err)
		return err
	}

	s.listErrs = &syncErrors{}
	s.source = &sourceState{}

	ctx, cancel := context.WithCancel(c.Context)
	defer cancel()

	// decided before the listings start. Returning while they run would let
	// them print after the logger is closed, which panics.
	isBatch := srcurl.IsWildcard()
	if !isBatch && !srcurl.IsRemote() {
		sourceClient, err := storage.NewClient(ctx, srcurl, s.srcStorageOpts())
		if err != nil {
			printError(s.fullCommand, s.op, err)
			return err
		}

		obj, err := sourceClient.Stat(ctx, srcurl)
		if err != nil {
			printError(s.fullCommand, s.op, err)
			return err
		}

		isBatch = obj != nil && obj.Type.IsDir()
	}

	// with one object as the source, everything else in the destination
	// would be stale.
	if s.delete && !isBatch {
		err := fmt.Errorf("--delete needs a directory or a wildcard as the source, %q is a single object", s.src)
		printError(s.fullCommand, s.op, err)
		return err
	}

	sourceObjects, destObjects, err := s.getSourceAndDestinationObjects(ctx, cancel, srcurl, dsturl)
	if err != nil {
		printError(s.fullCommand, s.op, err)
		return err
	}

	if isBatch && !srcurl.IsRemote() && !srcurl.IsWildcard() {
		root := srcurl.Clone()
		root.SetRelative(srcurl)
		if name := filepath.ToSlash(root.Relative()); name != "." {
			s.sourceRoot = name + "/"
		}
	}

	if s.delete {
		summaryExpectDeletes()
	}
	onlySource, onlyDest, commonObjects := compareObjects(sourceObjects, destObjects, isBatch)

	sourceObjects = nil
	destObjects = nil

	strategy := NewStrategy(s.sizeOnly, s.checksum) // create comparison strategy.
	pipeReader, pipeWriter := io.Pipe()             // create a reader, writer pipe to pass commands to run

	// If Run returns early (e.g. the context is cancelled), closing the reader
	// makes pending writes fail instead of blocking planRun forever.
	defer pipeReader.Close()

	// Create commands in background.
	var rejected int64 // objects planRun refused to generate a command for
	go s.planRun(ctx, c, cancel, onlySource, onlyDest, commonObjects, dsturl, strategy, pipeWriter, isBatch, &rejected)

	run := NewRun(c, pipeReader)
	// names in the generated commands may contain line breaks.
	run.generated = true
	err = run.Run(ctx)
	if n := atomic.LoadInt64(&rejected); n > 0 {
		err = multierror.Append(err, fmt.Errorf("%d object(s) were not synced", n))
	}
	// c.Context and not ctx, which is also canceled when sync gives up.
	return multierror.Append(err, s.listErrs.err(), c.Context.Err()).ErrorOrNil()
}

// compareObjects compares source and destination objects. It assumes that
// sourceObjects and destObjects channels are already sorted in ascending order.
// Returns objects those in only source, only destination
// and both.
func compareObjects(sourceObjects, destObjects chan *storage.Object, isSrcBatch bool) (chan *storage.Object, chan *url.URL, chan *ObjectPair) {
	var (
		srcOnly   = make(chan *storage.Object, extsortChannelBufferSize)
		dstOnly   = make(chan *url.URL, extsortChannelBufferSize)
		commonObj = make(chan *ObjectPair, extsortChannelBufferSize)
		srcName   string
		dstName   string
	)

	go func() {
		src, srcOk := <-sourceObjects
		dst, dstOk := <-destObjects

		defer close(srcOnly)
		defer close(dstOnly)
		defer close(commonObj)

		for {
			if srcOk {
				srcName = filepath.ToSlash(src.URL.Relative())
				if !isSrcBatch {
					srcName = src.URL.Base()
				}
			}
			if dstOk {
				dstName = filepath.ToSlash(dst.URL.Relative())
			}

			if srcOk && dstOk {
				if srcName < dstName {
					srcOnly <- src
					src, srcOk = <-sourceObjects
				} else if srcName == dstName { // if there is a match.
					commonObj <- &ObjectPair{src: src, dst: dst}
					src, srcOk = <-sourceObjects
					dst, dstOk = <-destObjects
				} else {
					summarySizeHint(deleteKey(dst.URL), dst.Size)
					dstOnly <- dst.URL
					dst, dstOk = <-destObjects
				}
			} else if srcOk {
				srcOnly <- src
				src, srcOk = <-sourceObjects
			} else if dstOk {
				summarySizeHint(deleteKey(dst.URL), dst.Size)
				dstOnly <- dst.URL
				dst, dstOk = <-destObjects
			} else /* if !srcOK && !dstOk */ {
				break
			}
		}
	}()

	return srcOnly, dstOnly, commonObj
}

// getSourceAndDestinationObjects returns source and destination objects from
// given URLs. The returned channels gives objects sorted in ascending order
// with respect to their url.Relative path. See also storage.Less.
func (s Sync) getSourceAndDestinationObjects(ctx context.Context, cancel context.CancelFunc, srcurl, dsturl *url.URL) (chan *storage.Object, chan *storage.Object, error) {
	sourceClient, err := storage.NewClient(ctx, srcurl, s.srcStorageOpts())
	if err != nil {
		return nil, nil, err
	}

	destClient, err := storage.NewClient(ctx, dsturl, s.dstStorageOpts())
	if err != nil {
		return nil, nil, err
	}

	listDestination, err := destinationLister(ctx, destClient, dsturl, s.dst)
	if err != nil {
		return nil, nil, err
	}

	var (
		sourceObjects = make(chan *storage.Object, extsortChannelBufferSize)
		destObjects   = make(chan *storage.Object, extsortChannelBufferSize)
	)

	extsortDefaultConfig := extsort.DefaultConfig()
	extsortConfig := &extsort.Config{
		ChunkSize:          extsortChunkSize,
		NumWorkers:         extsortDefaultConfig.NumWorkers,
		ChanBuffSize:       extsortChannelBufferSize,
		SortedChanBuffSize: extsortChannelBufferSize,
	}
	extsortDefaultConfig = nil

	// remember the symlinks a local source leaves out, their copies in the
	// destination must not be deleted.
	if local, ok := sourceClient.(*storage.Filesystem); ok && s.delete {
		local.OnSkippedSymlink = s.source.addSkippedLink
	}

	// get source objects.
	go func() {
		defer close(sourceObjects)
		unfilteredSrcObjectChannel := sourceClient.List(ctx, srcurl, s.followSymlinks)
		filteredSrcObjectChannel := make(chan extsort.SortType, extsortChannelBufferSize)

		go func() {
			defer close(filteredSrcObjectChannel)

			// S3 matches a key without a wildcard as a prefix, but it names
			// one object: "data" is not "data.csv".
			singleKey := srcurl.IsRemote() && !srcurl.IsWildcard()
			otherKeys := false

			// filter and redirect objects
			for st := range unfilteredSrcObjectChannel {
				if st.Err != nil && s.shouldStopSync(st.Err) {
					msg := log.ErrorMessage{
						Err:       cleanupError(st.Err),
						Command:   s.fullCommand,
						Operation: s.op,
					}
					log.Error(msg)
					s.listErrs.add(st.Err)
					cancel()
				}
				// a "directory" below the key is a key that shares its
				// prefix too, although the sync skips it anyway.
				if singleKey && st.Err == nil && st.Type.IsDir() {
					otherKeys = true
				}
				if s.shouldSkipSrcObject(st, true) {
					continue
				}
				if singleKey && st.URL.Path != srcurl.Path {
					otherKeys = true
					continue
				}
				s.source.objects.Add(1)
				filteredSrcObjectChannel <- sortObject{*st}
			}

			// the listing was not empty, so it did not report this itself.
			if otherKeys && s.source.objects.Load() == 0 {
				printError(s.fullCommand, s.op, storage.ErrNoObjectFound)
				s.listErrs.add(storage.ErrNoObjectFound)
			}
		}()

		var (
			sorter        *extsort.SortTypeSorter
			srcOutputChan <-chan extsort.SortType
		)

		sorter, srcOutputChan, srcErrCh := extsort.New(filteredSrcObjectChannel, sortObjectFromBytes, sortObjectLess, extsortConfig)
		sorter.Sort(ctx)

		for srcObject := range srcOutputChan {
			o := srcObject.(sortObject).Object
			sourceObjects <- &o
		}

		// read and print the external sort errors. The error channel is
		// closed by the sorter before it closes the output channel, so
		// this does not block once the loop above is done.
		s.printSortErrors(srcErrCh)
	}()

	// get destination objects.
	go func() {
		defer close(destObjects)
		unfilteredDestObjectsChannel := listDestination()
		filteredDstObjectChannel := make(chan extsort.SortType, extsortChannelBufferSize)

		go func() {
			defer close(filteredDstObjectChannel)
			// filter and redirect objects
			for dt := range unfilteredDestObjectsChannel {
				// an empty destination is normal. Any other error means
				// that the sync works with a part of the destination.
				if err := dt.Err; err != nil && err != storage.ErrNoObjectFound && !errorpkg.IsCancelation(err) {
					printError(s.fullCommand, s.op, err)
					s.listErrs.addDestination(err)
					if s.shouldStopSync(err) {
						cancel()
					}
				}
				if s.shouldSkipDstObject(dt) {
					continue
				}
				filteredDstObjectChannel <- *dt
			}
		}()

		var (
			dstSorter     *extsort.SortTypeSorter
			dstOutputChan <-chan extsort.SortType
		)

		dstSorter, dstOutputChan, dstErrCh := extsort.New(filteredDstObjectChannel, storage.FromBytes, storage.Less, extsortConfig)
		dstSorter.Sort(ctx)

		for destObject := range dstOutputChan {
			o := destObject.(storage.Object)
			destObjects <- &o
		}

		// read and print the external sort errors. The error channel is
		// closed by the sorter before it closes the output channel, so
		// this does not block once the loop above is done.
		s.printSortErrors(dstErrCh)
	}()

	return sourceObjects, destObjects, nil
}

// destinationLister returns a function that lists everything in the
// destination. dst is the destination as the user wrote it.
//
// The destination is a name, not a pattern: listing "a[1]/*" as a wildcard
// would return, and --delete would remove, the files in "a1".
func destinationLister(ctx context.Context, client storage.Storage, dsturl *url.URL, dst string) (func() <-chan *storage.Object, error) {
	if local, ok := client.(*storage.Filesystem); ok {
		if !strings.HasSuffix(dst, "/") {
			dst += "/"
		}
		dir, err := url.New(dst, url.WithRaw(true))
		if err != nil {
			return nil, err
		}
		return func() <-chan *storage.Object { return local.ListDir(ctx, dir) }, nil
	}

	// every key below the prefix, which may hold "*" or "?" with --raw.
	all, err := url.New("s3://" + dsturl.Bucket + "/*")
	if err != nil {
		return nil, err
	}
	all.Prefix = dsturl.Path
	if all.Prefix != "" && !strings.HasSuffix(all.Prefix, "/") {
		all.Prefix += "/"
	}
	return func() <-chan *storage.Object { return client.List(ctx, all, false) }, nil
}

// insideDestination reports whether u names something below the destination.
func insideDestination(dsturl, u *url.URL) bool {
	if dsturl.IsRemote() {
		prefix := dsturl.Path
		if prefix != "" && !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		return u.IsRemote() && u.Bucket == dsturl.Bucket &&
			len(u.Path) > len(prefix) && strings.HasPrefix(u.Path, prefix)
	}

	if u.IsRemote() {
		return false
	}
	root, err := filepath.Abs(dsturl.Absolute())
	if err != nil {
		return false
	}
	name, err := filepath.Abs(u.Absolute())
	if err != nil {
		return false
	}
	rel, err := filepath.Rel(root, name)
	return err == nil && rel != "." && rel != ".." &&
		!strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// filtered reports whether --exclude or --include leave out the object with
// the given name, relative to the root of the source or the destination.
func (s Sync) filtered(name string) bool {
	if len(s.excludePatterns) > 0 && isURLMatched(s.excludePatterns, name, "") {
		return true
	}
	return len(s.includePatterns) > 0 && !isURLMatched(s.includePatterns, name, "")
}

// filteredSource is filtered for a source object.
func (s Sync) filteredSource(u *url.URL, isBatch bool) bool {
	name := u.Base()
	if isBatch {
		name = filepath.ToSlash(u.Relative())
	}
	return s.filtered(strings.TrimPrefix(name, s.sourceRoot))
}

// printSortErrors prints the errors reported by the external sort. extsort
// sends a nil error when the context is cancelled while merging, so nil is
// skipped.
func (s Sync) printSortErrors(errCh <-chan error) {
	for err := range errCh {
		if err != nil {
			printError(s.fullCommand, s.op, err)
			s.listErrs.add(err)
		}
	}
}

// planRun prepares the commands and writes them to writer 'w'.
func (s Sync) planRun(
	ctx context.Context,
	c *cli.Context,
	cancel context.CancelFunc,
	onlySource chan *storage.Object,
	onlyDest chan *url.URL,
	common chan *ObjectPair,
	dsturl *url.URL,
	strategy SyncStrategy,
	w io.WriteCloser,
	isBatch bool,
	rejected *int64,
) {
	defer w.Close()

	// Always use raw mode since sync command generates commands
	// from raw S3 objects. Otherwise, generated copy command will
	// try to expand given source.
	//
	// --exclude and --include are applied here, where the names relative to
	// the source are known. The generated commands must not match them again
	// against the full path of one object.
	//
	// --summary-json belongs to the sync command: the generated commands
	// report to the summary of sync, they must not write files of their own.
	defaultFlags := map[string]interface{}{
		"raw":          true,
		"exclude":      nil,
		"include":      nil,
		"summary-json": nil,
	}

	commonDifferentSizeFlags := map[string]interface{}{
		"raw":          true,
		"exclude":      nil,
		"include":      nil,
		"summary-json": nil,
		"checksum":     nil,
	}

	// it should wait until both of the child goroutines for onlySource and common channels
	// are completed before closing the WriteCloser w to ensure that all URLs are processed.
	var wg sync.WaitGroup

	// writtenAs holds the local files that are written from a key spelled
	// differently, such as "a//b" for "a/b". aliased holds, case folded,
	// the names that already resolve to a local file although the listing of
	// the destination does not have them, as on a case insensitive file
	// system. Both are complete when onlySourceDone is closed.
	writtenAs := map[string]struct{}{}
	aliased := map[string]struct{}{}
	// unresolved says why the file that one of the source objects goes to
	// cannot be known.
	var unresolved error
	onlySourceDone := make(chan struct{})

	// only in source
	wg.Add(1)
	go func() {
		defer wg.Done()
		defer close(onlySourceDone)
		stopped := false
		var resolver *storage.LocalResolver
		if s.delete && !dsturl.IsRemote() {
			resolver = storage.NewLocalResolver(dsturl.Absolute())
		}
		for srcObject := range onlySource {
			if stopped {
				continue // drain, so the producer is not blocked
			}
			srcurl := srcObject.URL
			// noted before any reason to skip the object: a file that was
			// written from it earlier is still its copy.
			if resolver != nil {
				name := srcurl.Base()
				if isBatch {
					name = filepath.ToSlash(srcurl.Relative())
				}
				clean := path.Clean(strings.TrimLeft(name, "/"))
				// a name that leads out of the destination is never written
				// to, and the file system is not asked about it.
				local := filepath.IsLocal(filepath.FromSlash(clean))
				file, err := clean, error(nil)
				if local {
					file, err = resolver.Name(clean)
				}
				if err != nil {
					unresolved = err
				} else {
					if file != name {
						writtenAs[file] = struct{}{}
					}
					// checked before the object is copied, so that its own
					// download cannot be what is found.
					if local {
						if _, err := os.Lstat(filepath.Join(dsturl.Absolute(), filepath.FromSlash(clean))); err == nil {
							aliased[foldName(file)] = struct{}{}
						}
					}
				}
			}
			if s.filteredSource(srcurl, isBatch) {
				continue
			}
			if s.skipGlacier(srcObject) {
				continue
			}
			curDestURL, err := generateDestinationURL(srcurl, dsturl, isBatch)
			if err != nil {
				// refuse this object, keep syncing the others, and make
				// sure the command exits non-zero.
				printError(s.fullCommand, s.op, err)
				summaryFailed(0, err)
				atomic.AddInt64(rejected, 1)
				if s.exitOnError {
					stopped = true
					cancel()
				}
				continue
			}
			command, err := generateCommand(c, "cp", defaultFlags, srcurl, curDestURL)
			if err != nil {
				printDebug(s.op, err, srcurl, curDestURL)
				continue
			}
			fmt.Fprintln(w, command)
		}
	}()

	// both in source and destination
	wg.Add(1)
	go func() {
		defer wg.Done()
		for commonObject := range common {
			sourceObject, destObject := commonObject.src, commonObject.dst
			curSourceURL, curDestURL := sourceObject.URL, destObject.URL
			if s.filteredSource(curSourceURL, isBatch) {
				continue
			}
			err := strategy.ShouldSync(sourceObject, destObject) // check if object should be copied.
			if err != nil {
				printDebug(s.op, err, curSourceURL, curDestURL)
				summarySkipped(sourceObject.Size)
				continue
			}
			if s.skipGlacier(sourceObject) {
				continue
			}

			flags := defaultFlags
			if s.checksum && sourceObject.Size != destObject.Size {
				// the sizes differ, so the content differs too and there is
				// nothing to compare when the object is copied.
				flags = commonDifferentSizeFlags
			}
			command, err := generateCommand(c, "cp", flags, curSourceURL, curDestURL)
			if err != nil {
				printDebug(s.op, err, curSourceURL, curDestURL)
				continue
			}
			fmt.Fprintln(w, command)
		}
	}()

	// only in destination
	wg.Add(1)
	go func() {
		defer wg.Done()
		if s.delete {
			// unfortunately we need to read them all!
			// or rewrite generateCommand function?
			dstURLs := make([]*url.URL, 0, extsortChunkSize)

			for d := range onlyDest {
				// objects filtered out by --exclude/--include are not part
				// of the sync, so they must not be deleted from the
				// destination either.
				//
				// Match on the path relative to the destination, the same
				// one compareObjects uses. Matching the cleaned absolute path
				// against the raw prefix breaks for spellings like ./dst/.
				// a source directory written without a slash has two
				// views of a destination name, with its own name and
				// without it. Delete only what is in scope in both.
				name := filepath.ToSlash(d.Relative())
				if s.filtered(name) || s.filtered(strings.TrimPrefix(name, s.sourceRoot)) {
					continue
				}
				dstURLs = append(dstURLs, d)
			}

			// whatever produced the list, nothing outside the destination is
			// deleted.
			for _, d := range dstURLs {
				if !insideDestination(dsturl, d) {
					err := fmt.Errorf("not deleting: %q is outside the destination %q", d, dsturl)
					printError(s.fullCommand, s.op, err)
					s.listErrs.add(err)
					return
				}
			}

			// keep what belongs to a source entry that is not in the
			// comparison under the same name.
			<-onlySourceDone
			var resolver *storage.LocalResolver
			if !dsturl.IsRemote() {
				resolver = storage.NewLocalResolver(dsturl.Absolute())
			}
			kept := dstURLs[:0]
			for _, d := range dstURLs {
				rel := filepath.ToSlash(d.Relative())
				file := rel
				if resolver != nil {
					resolved, err := resolver.Name(rel)
					if err != nil {
						unresolved = err
						continue
					}
					file = resolved
				}
				_, written := writtenAs[file]
				_, sameFile := aliased[foldName(file)]
				// the listing does not go into linked directories, so a
				// name that now leads through a link has changed since.
				if file != rel || written || sameFile || s.source.coveredBySkippedLink(rel) {
					continue
				}
				kept = append(kept, d)
			}
			dstURLs = kept

			if unresolved != nil {
				err := fmt.Errorf("not deleting: cannot tell which file is written: %w", unresolved)
				printError(s.fullCommand, s.op, err)
				s.listErrs.add(err)
				return
			}

			if len(dstURLs) == 0 {
				return
			}

			// Both listings are complete by now. If the source listing
			// failed part way (an unreadable directory, a failed page), the
			// objects it missed would look like they exist only in the
			// destination, so deleting would remove data that is still
			// present at the source.
			if s.listErrs.destinationIncomplete() {
				printError(s.fullCommand, s.op, errors.New("not deleting: destination listing incomplete"))
				return
			}
			if s.listErrs.incomplete() {
				printError(s.fullCommand, s.op, errors.New("not deleting: source listing incomplete"))
				return
			}

			// An interrupted listing is incomplete too, and deleting local
			// files does not stop on cancellation by itself.
			if ctx.Err() != nil {
				return
			}

			// A source that matched nothing is more often a typo, a wrong
			// bucket or a lost mount than a wish to empty the destination.
			if s.source.objects.Load() == 0 {
				err := errors.New("not deleting: the source matched no objects (use rm to empty the destination)")
				printError(s.fullCommand, s.op, err)
				s.listErrs.add(err)
				return
			}

			// --exclude and --include are already applied above, relative to
			// the destination prefix. Omit them from the generated rm command,
			// which would match them against the full object key instead.
			rmFlags := map[string]interface{}{
				"raw":          true,
				"exclude":      nil,
				"include":      nil,
				"summary-json": nil,
			}

			// all commands are generated before the first one is written, so
			// that a failure does not leave the deletion half done.
			var commands []string
			for start := 0; start < len(dstURLs); start += deleteBatchSize {
				end := start + deleteBatchSize
				if end > len(dstURLs) {
					end = len(dstURLs)
				}
				command, err := generateCommand(c, "rm", rmFlags, dstURLs[start:end]...)
				if err != nil {
					printDebug(s.op, err, dstURLs[start:end]...)
					return
				}
				commands = append(commands, command)
			}
			for _, command := range commands {
				fmt.Fprintln(w, command)
			}
		} else {
			// we only need  to consume them from the channel so that rest of the objects
			// can be sent to channel.
			for d := range onlyDest {
				_ = d
			}
		}
	}()

	wg.Wait()
}

// generateDestinationURL generates destination url for given
// source url if it would have been in destination.
func generateDestinationURL(srcurl, dsturl *url.URL, isBatch bool) (*url.URL, error) {
	objname := srcurl.Base()
	if isBatch {
		objname = srcurl.Relative()
	}

	if dsturl.IsRemote() {
		if dsturl.IsPrefix() || dsturl.IsBucket() {
			return dsturl.Join(objname), nil
		}
		return dsturl.Clone(), nil
	}

	return dsturl.JoinInside(objname)
}

// shouldSkipObject checks is object should be skipped.
func (s Sync) shouldSkipSrcObject(object *storage.Object, verbose bool) bool {
	if object.Type.IsDir() || errorpkg.IsCancelation(object.Err) {
		return true
	}

	if err := object.Err; err != nil {
		if verbose {
			printError(s.fullCommand, s.op, err)
			s.listErrs.add(err)
		}
		return true
	}

	return false
}

// skipGlacier reports whether object, which would have to be copied, is on
// Glacier storage and must be left alone. It follows the same flags as cp.
//
// It is asked only when a copy is planned: a Glacier object stays in the
// comparison, so that --delete keeps its copy in the destination.
func (s Sync) skipGlacier(object *storage.Object) bool {
	if !object.StorageClass.IsGlacier() || s.forceGlacierTransfer {
		return false
	}
	if !s.ignoreGlacierWarnings {
		err := fmt.Errorf("object '%v' is on Glacier storage", object)
		printError(s.fullCommand, s.op, err)
	}
	summarySkipped(object.Size)
	return true
}

func (s Sync) shouldSkipDstObject(object *storage.Object) bool {
	return object.Type.IsDir() || object.Err != nil
}

// shouldStopSync determines whether a sync process should be stopped or not.
func (s Sync) shouldStopSync(err error) bool {
	if err == storage.ErrNoObjectFound {
		return false
	}
	// A cancelation is the result of an earlier failure (or of the user
	// interrupting), not a failure of its own. Reporting it would print an
	// extra error line after the one that caused the cancelation.
	if errorpkg.IsCancelation(err) {
		return false
	}
	if awsErr, ok := err.(awserr.Error); ok {
		switch awsErr.Code() {
		case "AccessDenied", "NoSuchBucket":
			return true
		}
	}
	return s.exitOnError
}
