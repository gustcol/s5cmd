![Github Actions Status](https://github.com/gustcol/s5cmd/actions/workflows/ci.yml/badge.svg)

![](./doc/s5cmd_header.jpg)

## About this fork

This is a maintained fork of [peak/s5cmd](https://github.com/peak/s5cmd). Upstream has had no
commits since June 2025 and no release since v2.3.0 (December 2024), while bug reports and pull
requests keep piling up. This fork keeps `s5cmd` compatible with upstream (same commands, same
flags) and ships fixes for the bugs that hurt in production.

Every change is tested with the unit and end-to-end suites and also against real S3-compatible
servers (MinIO, RustFS) over the network, comparing the behavior with upstream v2.3.0.

Note: s5cmd still uses aws-sdk-go v1, which is end of life. A move to aws-sdk-go-v2 is planned.

### What's new

See [CHANGELOG.md](./CHANGELOG.md) for every item, with numbers and credits.

#### v2.6.0: data integrity

All new options are off by default, so nothing changes unless you ask for it.

- **End-to-end upload checksums:** `--checksum-algorithm CRC32C|CRC32|SHA256|SHA1` for `cp`,
  `mv` and `sync`. The checksum of the data (of each part for multipart uploads) is sent with the
  request, and S3 checks it and stores it with the object. It also works with `--unsigned-payload`
  and `--no-content-md5`. On a 1 GiB upload, CRC32C cost about 7% more client CPU and SHA256
  about 26%. See [End-to-end checksums on upload](#end-to-end-checksums-on-upload---checksum-algorithm).
- **Verified downloads:** `--verify` compares each downloaded file with the checksum or MD5 ETag
  of the object, multipart objects included. A mismatch exits 1, removes the temporary file,
  keeps an existing destination, and `mv` keeps the source. `--verify-strict` also fails when an
  object cannot be verified. See [Verifying downloads](#verifying-downloads---verify).
- **Content-based sync:** `sync --checksum` compares objects of the same size by content instead
  of modification time. It catches a file edited to the same size with an old mtime and skips a
  file that was only touched.
- **Job summary:** `--summary-json FILE` for `cp`, `mv`, `sync` and `rm` writes counts, bytes,
  duration, throughput, cancel state and the first errors to a JSON file. See
  [Job summary](#job-summary).
- **Fix:** `mv` from S3 to a local file deleted the object before the download was renamed into
  place, so a failed rename could lose the only copy. The object is now deleted after the rename.

#### v2.5.0: TLS options, HTTP transport and upload CPU

- **Behavior change:** `--transport auto` (the default) uses HTTP/1.1. v2.4.0 negotiated HTTP/2
  with servers that offered it and sent every request over one connection, which was much slower
  (4 GiB over TLS through Caddy: 1.6 s with HTTP/1.1 instead of 7.8 s). AWS S3 only speaks
  HTTP/1.1, so nothing changes there. Use `--transport http2` to get HTTP/2 back.
- **TLS:** `--ca-cert`, `--client-cert` and `--client-key` for private CAs and mutual TLS.
- **HTTP transport:** `--transport auto|http1|http2` and `--transport-conns N` (8 by default)
  to spread HTTP/2 over several connections. See
  [TLS and HTTP protocol options](#tls-and-http-protocol-options).
- **Upload CPU:** `--unsigned-payload` (https only) and `--no-content-md5` skip hashing the body.
  With both, a 4 GiB upload over TLS used 1.8 s of client CPU instead of 13.5 s. They trade away
  integrity checks, so read
  [Upload options](#upload-options---unsigned-payload-and---no-content-md5) first.
- **Fixes:** `AWS_CA_BUNDLE` no longer breaks HTTP/1.1 against servers that offer HTTP/2, and the
  CA bundle is used by every HTTP/2 connection.

#### v2.4.0: first release of the fork

Breaking changes first, then the rest.

| Issue | What was wrong | What changed |
|---|---|---|
| [#851](https://github.com/peak/s5cmd/issues/851) | `--log debug` and `--log trace` printed to stdout, mixed with the command output, which broke scripts and `--json` pipelines. | DEBUG and TRACE messages go to stderr. Results stay on stdout. **Breaking change** if a script parsed DEBUG lines from stdout. |
| [#869](https://github.com/peak/s5cmd/issues/869) | `sync` printed listing errors (wrong name, empty wildcard, access denied) and still exited with 0. | `sync` exits with 1 when listing or planning fails. **Breaking change** for scripts that relied on exit 0. |
| [#817](https://github.com/peak/s5cmd/issues/817) | `--humanize` printed sizes below 1K without a unit. | They get a `B` suffix (`123B`). **Breaking change** for scripts that parse the number. |
| [#872](https://github.com/peak/s5cmd/issues/872) | An object key like `data/../../evil` was written outside the local destination by `cp`, `mv` and `sync`. | Such keys are refused with an error, the rest are still processed, and the command exits non-zero. |
| [#815](https://github.com/peak/s5cmd/issues/815) | `sync --delete` deleted destination objects excluded by `--exclude` or not matched by `--include`. | Filtered-out objects are left alone. |
| [#816](https://github.com/peak/s5cmd/issues/816) | `sync` ignored `--source-region` and `--destination-region` when listing. | The listing uses them. |
| [#834](https://github.com/peak/s5cmd/issues/834) | Objects whose key ends with `/` (directory markers) could not be deleted, and `rm 's3://bucket/path/*'` skipped them silently. | `rm` deletes them, with `--raw` or with a wildcard. Plain prefixes are still never deleted. |
| [#839](https://github.com/peak/s5cmd/issues/839) | `cp --no-clobber` checked the destination in the source region. | The check uses the destination region. |
| [#615](https://github.com/peak/s5cmd/issues/615) | Ctrl+C made `s5cmd` exit with a normal error code, so `while true; do s5cmd ...; done` kept running. | After cleanup, `s5cmd` terminates itself with the same signal. On Windows it exits with 130. |
| [#835](https://github.com/peak/s5cmd/issues/835) | `sync` did not compile against newer `lanrat/extsort` releases. | The sort output channels are receive-only. |

Also in this release:

- **Stability:** data race fixes in the progress bar, statistics and log, no `os.Exit` from
  workers in `cp` and `sync`, nil pointer guards, a safe file handle in dry-run mode, and worker
  panics reported as errors.
- **Parallelism:** queued tasks stop on cancel, the open file limit is raised to the hard limit,
  the HTTP connection pool follows `--numworkers` x `--concurrency`, and `benchmark/` has a
  matrix script. See [Maximum throughput](#maximum-throughput) for settings per workload.
- **Toolchain:** Go 1.26 or newer, updated dependencies, CI on Linux, macOS and Windows.

See [CHANGELOG.md](./CHANGELOG.md) for details per release.

## Overview
`s5cmd` is a very fast S3 and local filesystem execution tool. It comes with support
for a multitude of operations including tab completion and wildcard support
for files, which can be very handy for your object storage workflow while working
with large number of files.

There are already other utilities to work with S3 and similar object storage
services, thus it is natural to wonder what `s5cmd` has to offer that others don't.

In short, *`s5cmd` offers a very fast speed.*
Thanks to [Joshua Robinson](https://github.com/joshuarobinson) for his
study and experimentation on `s5cmd;` to quote his medium [post](https://medium.com/@joshua_robinson/s5cmd-for-high-performance-object-storage-7071352cc09d):
> For uploads, s5cmd is 32x faster than s3cmd and 12x faster than aws-cli.
>For downloads, s5cmd can saturate a 40Gbps link (~4.3 GB/s), whereas s3cmd
>and aws-cli can only reach 85 MB/s and 375 MB/s respectively.

If you would like to know more about performance of `s5cmd` and the
reasons for its fast speed, refer to [benchmarks](./README.md#Benchmarks) section
## Features
![](./doc/usage.png)

`s5cmd` supports wide range of object management tasks both for cloud
storage services and local filesystems.

- List buckets and objects
- Upload, download or delete objects
- Move, copy or rename objects
- Set Server Side Encryption using AWS Key Management Service (KMS)
- Set Access Control List (ACL) for objects/files on the upload, copy, move.
- Print object contents to stdout
- Select JSON records from objects using SQL expressions
- Create or remove buckets
- Summarize objects sizes, grouping by storage class
- Wildcard support for all operations
- Multiple arguments support for delete operation
- Command file support to run commands in batches at very high execution speeds
- Dry run support
- [S3 Transfer Acceleration](https://docs.aws.amazon.com/AmazonS3/latest/dev/transfer-acceleration.html) support
- Google Cloud Storage (and any other S3 API compatible service) support
- Structured logging for querying command outputs
- Shell auto-completion
- S3 ListObjects API backward compatibility

## Installation

### Binaries

Pre-built binaries for Linux, macOS and Windows are on this fork's
[Releases](https://github.com/gustcol/s5cmd/releases) page from v2.4.0 on.

### Build from source

You need [Go](https://go.dev/dl/) 1.26 or newer and `make`.

    git clone https://github.com/gustcol/s5cmd
    cd s5cmd
    make build
    ./s5cmd version

`go install github.com/gustcol/s5cmd/v2@master` does not work yet, because the module path is
still `github.com/peak/s5cmd/v2` to stay compatible with upstream imports.

### Docker

    git clone https://github.com/gustcol/s5cmd && cd s5cmd
    docker build -t s5cmd .
    docker run --rm -v ~/.aws:/root/.aws s5cmd <S3 operation>

ℹ️ `/aws` is the working directory of the image. Mount your current directory there to run
`s5cmd` as if it were installed locally:

    docker run --rm -v $(pwd):/aws -v ~/.aws:/root/.aws s5cmd <S3 operation>

### Upstream packages

Homebrew (`peak/tap/s5cmd`), the `peakcom/s5cmd` Docker image, MacPorts, conda-forge and the
FreeBSD port install **upstream** s5cmd v2.3.0, without the fixes above.

## Usage

`s5cmd` supports multiple-level wildcards for all S3 operations. This is
achieved by listing all S3 objects with the prefix up to the first wildcard,
then filtering the results in-memory. For example, for the following command;

    s5cmd cp 's3://bucket/logs/2020/03/*' .

first a `ListObjects` request is send, then the copy operation will be executed
against each matching object, in parallel.


### Specifying credentials

`s5cmd` uses official AWS SDK to access S3. SDK requires credentials to sign
requests to AWS. Credentials can be provided in a [variety of ways](https://docs.aws.amazon.com/cli/latest/userguide/cli-configure-files.html):

- Command line options `--profile` to use a named profile, `--credentials-file` flag to use the specified credentials file

    ```sh
    # Use your company profile in AWS default credential file
    s5cmd --profile my-work-profile ls s3://my-company-bucket/

    # Use your company profile in your own credential file
    s5cmd --credentials-file ~/.your-credentials-file --profile my-work-profile ls s3://my-company-bucket/
    ```

- Environment variables

    ```sh
    # Export your AWS access key and secret pair
    export AWS_ACCESS_KEY_ID='<your-access-key-id>'
    export AWS_SECRET_ACCESS_KEY='<your-secret-access-key>'
    export AWS_PROFILE='<your-profile-name>'
    export AWS_REGION='<your-bucket-region>'

    s5cmd ls s3://your-bucket/
    ```

- If `s5cmd` runs on an Amazon EC2 instance, EC2 IAM role
- If `s5cmd` runs on EKS, Kube IAM role
- Or, you can send requests anonymously with `--no-sign-request` option

    ```sh
    # List objects in a public bucket
    s5cmd --no-sign-request ls s3://public-bucket/
    ```

### Login services and `--endpoint-url`

`--endpoint-url` (and `S3_ENDPOINT_URL`) is the address of S3 only. Requests to STS, SSO and SSO token refresh, made for
assumed roles, web identity and SSO profiles, go to their usual AWS addresses. If your own server provides them, as MinIO
does for STS, set the address for that service:

```shell
export AWS_ENDPOINT_URL_STS=https://minio.internal:9000
# also supported: AWS_ENDPOINT_URL_SSO and AWS_ENDPOINT_URL_SSO_OIDC
```

### TLS and HTTP protocol options

```shell
# private CA
s5cmd --ca-cert /etc/ssl/my-ca.pem --endpoint-url https://s3.internal:9000 ls

# mutual TLS
s5cmd --ca-cert my-ca.pem --client-cert client.pem --client-key client.key \
    --endpoint-url https://s3.internal:9000 ls s3://bucket

# HTTP/1.1 is the default, HTTP/2 has to be asked for
s5cmd --transport http2 cp 's3://bucket/*' .
S5CMD_TRANSPORT=http2 s5cmd cp 's3://bucket/*' .
```

- `--ca-cert FILE`: PEM bundle of trusted CAs. It **replaces** the system root pool, the same way `AWS_CA_BUNDLE` and `curl --cacert` do. If `AWS_CA_BUNDLE` (or `ca_bundle` in the shared AWS config) is also set, `--ca-cert` wins. Without `--ca-cert`, `AWS_CA_BUNDLE` is honored as the AWS SDK does.
- `--client-cert FILE` and `--client-key FILE`: PEM client certificate and key for mutual TLS. Both are required together. The SDK variables `AWS_SDK_GO_CLIENT_TLS_CERT` and `AWS_SDK_GO_CLIENT_TLS_KEY` still work; if both they and the flags are set, the flag certificate is offered first.
- `--no-verify-ssl` still turns off server certificate verification, whatever the other options say.
- `--transport auto|http1|http2` (env `S5CMD_TRANSPORT`):
  - `auto` (default): HTTP/1.1. Go would otherwise send every request over one HTTP/2 connection whenever a TLS front end such as Caddy or nginx offers h2, which made a 4 GiB download about 5 times slower in our tests. AWS S3 only speaks HTTP/1.1, so nothing changes there.
  - `http1`: HTTP/1.1 only. Parallelism comes from many TCP connections, sized by `--numworkers` x `--concurrency`.
  - `http2`: HTTP/2 only. The request fails if the server does not negotiate `h2`. Requests are spread over `--transport-conns` connections (see below).
  - The negotiated protocol (`HTTP/1.1` or `HTTP/2.0`) is logged once per protocol: with `--log debug` when `--transport` is set explicitly, and with `--log trace` for `auto`.

#### Upload options: `--unsigned-payload` and `--no-content-md5`

For every part it uploads, the AWS SDK reads the whole body once to compute an MD5 and a SHA-256, and only then starts sending. In a profile of a 4 GiB upload over TLS this was about 75% of the client CPU. Two options, both off by default, skip that work:

- `--unsigned-payload`: send `X-Amz-Content-Sha256: UNSIGNED-PAYLOAD`, so the body is not part of the request signature. It only applies to `https` endpoints; over plain HTTP the option is ignored with a one-time warning and the request is signed as usual, because without TLS the hash is the only thing that ties the signature to the body. The body is then protected by TLS only.
- `--no-content-md5`: do not send a `Content-MD5` header. The server then does not check the uploaded body against an MD5, so corruption between the client and the server (for example on the plain HTTP hop behind a TLS proxy) is no longer caught by the server. It only affects `PutObject` and `UploadPart`; other operations such as `rm` with several objects still send `Content-MD5`, because S3 requires it. **Buckets with Object Lock reject uploads without `Content-MD5` or a checksum**, so do not use this option with them.

With both options there is no end-to-end check of the uploaded body at all except what TLS gives you: no signature over the body and no MD5 on the server. Use them together for the full effect only when that is acceptable. 4 x 1 GiB upload over TLS, RustFS behind Caddy: 3.6 s and 13.5 s of client CPU by default, 2.5 s and 1.8 s of client CPU with both options.

#### `--transport-conns` and HTTP/2 throughput

Go sends all requests to one host over a single HTTP/2 connection, so a bulk copy is limited by what one TCP stream and one core can do, however many workers you run. `--transport http2` therefore opens `--transport-conns N` independent connections (env `S5CMD_TRANSPORT_CONNS`, default 8) and uses them round-robin. Each one has its own TLS state, flow-control windows and idle pool, and all share the same TLS settings.

`--transport-conns` is ignored (with a debug message) for `auto` and `http1`. With `--transport-conns 1`, HTTP/2 uses one connection as Go does by default. `--ca-cert`, `AWS_CA_BUNDLE`, `ca_bundle` in the shared AWS config and `AWS_SDK_GO_CLIENT_TLS_CERT`/`_KEY` work the same as in the other modes.

One measurement, 4 GiB over a 40 Gbit LAN with a TLS reverse proxy in front of the S3 server (single runs, treat differences under 15% as noise):

| Connections | Download | Upload |
|---|---|---|
| HTTP/2, 1 | 6.9 s | 14.9 s |
| HTTP/2, 4 | 2.4 s | 4.7 s |
| HTTP/2, 8 | 2.0 s | 3.5 s |
| HTTP/2, 16 | 1.7 s | 2.8 s |
| HTTP/1.1 | 1.2 s | 2.4 s |

HTTP/1.1 is still the fastest here. HTTP/2 helps when the server or a proxy only offers h2, or when new connections are expensive.

Going past 8 connections did not help in two more tests on one host (4 GiB over TLS, with the S3 server on 8 and on 16 cores): 8, 16 and 32 connections all downloaded in 1.6 to 2.1 s and uploaded in 3.2 to 3.7 s, and none beat HTTP/1.1 (1.5 to 2.0 s and 2.8 to 3.6 s). 32 connections cost 30% more client CPU on download in the first test. That is why the default is 8.

### Region detection

While executing the commands, `s5cmd` detects the region according to the following order of priority:

1. `--source-region` or `--destination-region` flags of `cp` command.
2. `AWS_REGION` environment variable.
3. Region section of AWS profile.
4. Auto detection from bucket region (via `HeadBucket` API call).
5. `us-east-1` as default region.

### Examples

#### Check if a bucket exists

    s5cmd head s3://bucket/

#### Print a remote object's metadata

    s5cmd head s3://bucket/object.gz

#### Download a single S3 object

    s5cmd cp s3://bucket/object.gz .

#### Download multiple S3 objects

Suppose we have the following objects:
```
s3://bucket/logs/2020/03/18/file1.gz
s3://bucket/logs/2020/03/19/file2.gz
s3://bucket/logs/2020/03/19/originals/file3.gz
```

    s5cmd cp 's3://bucket/logs/2020/03/*' logs/


`s5cmd` will match the given wildcards and arguments by doing an efficient
search against the given prefixes. All matching objects will be downloaded in
parallel. `s5cmd` will create the destination directory if it is missing.

`logs/` directory content will look like:

```
$ tree
.
└── logs
    ├── 18
    │   └── file1.gz
    └── 19
        ├── file2.gz
        └── originals
            └── file3.gz

4 directories, 3 files
```

ℹ️ `s5cmd` preserves the source directory structure by default. If you want to
flatten the source directory structure, use the `--flatten` flag.

    s5cmd cp --flatten 's3://bucket/logs/2020/03/*' logs/

`logs/` directory content will look like:

```
$ tree
.
└── logs
    ├── file1.gz
    ├── file2.gz
    └── file3.gz

1 directory, 3 files
```

#### Upload a file to S3

    s5cmd cp object.gz s3://bucket/

 by setting server side encryption (*aws kms*) of the file:

    s5cmd cp -sse aws:kms -sse-kms-key-id <your-kms-key-id> object.gz s3://bucket/

 by setting Access Control List (*acl*) policy of the object:

    s5cmd cp -acl bucket-owner-full-control object.gz s3://bucket/

#### Upload multiple files to S3

    s5cmd cp directory/ s3://bucket/

Will upload all files at given directory to S3 while keeping the folder hierarchy
of the source.

#### Stream stdin to S3
You can upload remote objects by piping stdin to `s5cmd`:

    curl https://github.com/peak/s5cmd/ | s5cmd pipe s3://bucket/s5cmd.html

Or you can compress the data before uploading:

    gzip -c file | s5cmd pipe s3://bucket/file.gz

#### Delete an S3 object

    s5cmd rm s3://bucket/logs/2020/03/18/file1.gz

#### Delete multiple S3 objects

    s5cmd rm 's3://bucket/logs/2020/03/19/*'

Will remove all matching objects:

```
s3://bucket/logs/2020/03/19/file2.gz
s3://bucket/logs/2020/03/19/originals/file3.gz
```

`s5cmd` utilizes S3 delete batch API. If matching objects are up to 1000,
they'll be deleted in a single request. However, it should be noted that commands such as

    s5cmd rm s3://bucket-foo/object s3://bucket-bar/object

are not supported by `s5cmd` and result in error (since we have 2 different buckets), as it is in odds with the benefit of performing batch delete requests. Thus, if in need, one can use `s5cmd run` mode for this case, i.e,

    $ s5cmd run
    rm s3://bucket-foo/object
    rm s3://bucket-bar/object

more details and examples on `s5cmd run` are presented in a [later section](./README.md#L293).

#### Copy objects from S3 to S3

`s5cmd` supports copying objects on the server side as well.

    s5cmd cp 's3://bucket/logs/2020/*' s3://bucket/logs/backup/

Will copy all the matching objects to the given S3 prefix, respecting the source
folder hierarchy.

⚠️ Copying objects (from S3 to S3) larger than 5GB is not supported yet. We have
an [open ticket](https://github.com/peak/s5cmd/issues/29) to track the issue.

#### Using Exclude and Include Filters
`s5cmd` supports the `--exclude` and `--include` flags, which can be used to specify patterns for objects to be excluded or included in commands.

- The `--exclude` flag specifies objects that should be excluded from the operation. Any object that matches the pattern will be skipped.
- The `--include` flag specifies objects that should be included in the operation. Only objects that match the pattern will be handled.
- If both flags are used, `--exclude` has precedence over `--include`. This means that if an object URL matches any of the `--exclude` patterns, the object will be skipped, even if it also matches one of the `--include` patterns.
- The order of the flags does not affect the results (unlike `aws-cli`).

The command below will delete only objects that end with `.log`.

    s5cmd rm --include "*.log" 's3://bucket/logs/2020/*'

The command below will delete all objects except those that end with `.log` or `.txt`.

    s5cmd rm --exclude "*.log" --exclude "*.txt" 's3://bucket/logs/2020/*'

If you wish, you can use multiple flags, like below. It will download objects that start with `request` or end with `.log`.

    s5cmd cp --include "*.log" --include "request*" 's3://bucket/logs/2020/*' .

Using a combination of `--include` and `--exclude` also possible. The command below will only sync objects that end with `.log` or `.txt` but exclude those that start with `access_`. For example, `request.log`, and `license.txt` will be included, while `access_log.txt`, and `readme.md` are excluded.

    s5cmd sync --include "*.log" --exclude "access_*" --include "*.txt" 's3://bucket/logs/*' .
#### Select JSON object content using SQL

`s5cmd` supports the `SelectObjectContent` S3 operation, and will run your
[SQL query](https://docs.aws.amazon.com/AmazonS3/latest/userguide/s3-glacier-select-sql-reference.html)
against objects matching normal wildcard syntax and emit matching JSON records via stdout. Records
from multiple objects will be interleaved, and order of the records is not guaranteed (though it's
likely that the records from a single object will arrive in-order, even if interleaved with other
records).

    $ s5cmd select --compression GZIP \
      --query "SELECT s.timestamp, s.hostname FROM S3Object s WHERE s.ip_address LIKE '10.%' OR s.application='unprivileged'" \
      s3://bucket-foo/object/2021/*
    {"timestamp":"2021-07-08T18:24:06.665Z","hostname":"application.internal"}
    {"timestamp":"2021-07-08T18:24:16.095Z","hostname":"api.github.com"}

At the moment this operation _only_ supports JSON records selected with SQL. S3 calls this
lines-type JSON, but it seems that it works even if the records aren't line-delineated. YMMV.

#### Count objects and determine total size

    $ s5cmd du --humanize 's3://bucket/2020/*'

    30.8M bytes in 3 objects: s3://bucket/2020/*

#### Run multiple commands in parallel

The most powerful feature of `s5cmd` is the commands file. Thousands of S3 and
filesystem commands are declared in a file (or simply piped in from another
process) and they are executed using multiple parallel workers. Since only one
program is launched, thousands of unnecessary fork-exec calls are avoided. This
way S3 execution times can reach a few thousand operations per second.

    s5cmd run commands.txt

or

    cat commands.txt | s5cmd run

`commands.txt` content could look like:

```
cp 's3://bucket/2020/03/*' logs/2020/03/

# line comments are supported
rm s3://bucket/2020/03/19/file2.gz

# empty lines are OK too like above

# rename an S3 object
mv s3://bucket/2020/03/18/file1.gz s3://bucket/2020/03/18/original/file.gz
```

#### Sync
`sync` command synchronizes S3 buckets, prefixes, directories and files between S3 buckets and prefixes as well.
It compares files between source and destination, taking source files as **source-of-truth**;

* copies files those do not exist in destination
* copies files those exist in both locations if the comparison made with sync strategy allows it so

It makes a one way synchronization from source to destination without modifying any of the source files and deleting any of the destination files (unless `--delete` flag has passed).

Suppose we have following files;
```
   -  29 Sep 10:00 .
5000  29 Sep 11:00 ├── favicon.ico
 300  29 Sep 10:00 ├── index.html
  50  29 Sep 10:00 ├── readme.md
  80  29 Sep 11:30 └── styles.css
```

```
s5cmd ls s3://bucket/static/
2021/09/29 10:00:01               300 index.html
2021/09/29 11:10:01                10 readme.md
2021/09/29 10:00:01                90 styles.css
2021/09/29 11:10:01                10 test.html
```
running would;
* copy `favicon.ico`
  * file does not exist in destination.
* copy `styles.css`
  * source file is newer than to remote counterpart.
* copy `readme.md`
  * even though the source one is older, it's size differs from the destination one; assuming source file is the source of truth.
```
s5cmd sync . s3://bucket/static/

cp favicon.ico s3://bucket/static/favicon.ico
cp styles.css s3://bucket/static/styles.css
cp readme.md s3://bucket/static/readme.md
```

Running with `--delete` flag would delete files those do not exist in the source;
```
s5cmd sync --delete . s3://bucket/static/

rm s3://bucket/test.html
cp favicon.ico s3://bucket/static/favicon.ico
cp styles.css s3://bucket/static/styles.css
cp readme.md s3://bucket/static/readme.md
```

It's also possible to use wildcards to sync only a subset of files.

To sync only `.html` files in S3 bucket above to same local file system;

```
s5cmd sync 's3://bucket/static/*.html' .

cp s3://bucket/prefix/index.html index.html
cp s3://bucket/prefix/test.html test.html
```

We don't support syncing between 2 storage endpoints out of the box. The current solution is to sync remote objects to your local disk first, then sync your local files to the target remote storage. For example, if you'd like to sync S3 and Google Cloud Storage:

```
s5cmd sync 's3://s3-bucket/path/*' download_folder/

s5cmd --endpoint-url <gcs-endpoint> sync 'download_folder/*' s3://gcs-bucket/path/
```

##### Strategy
###### Default
By default `s5cmd` compares files' both size **and** modification times, treating source files as **source of truth**. Any difference in size or modification time would cause `s5cmd` to copy source object to destination.

mod time    |  size        |  should sync
------------|--------------|-------------
src > dst   |  src != dst  |  ✅
src > dst   |  src == dst  |  ✅
src <= dst  |  src != dst  |  ✅
src <= dst  |  src == dst  |  ❌

###### Size only
With `--size-only` flag, it's possible to use the strategy that would only compare file sizes. Source treated as **source of truth** and any difference in sizes would cause `s5cmd` to copy source object to destination.

mod time   |  size        |  should sync
-----------|--------------|-------------
src > dst  |  src != dst  |  ✅
src > dst  |  src = dst   |  ❌
src <= dst  |  src != dst  |  ✅
src <= dst  |  src == dst  |  ❌

###### Checksum
`--checksum` compares the content of objects, not their modification time. The default strategy cannot see a file that was changed to something of the same size when its modification time is not newer than the object (restored from a backup, copied with preserved times, edited by a tool that resets the time), and `--size-only` cannot either. With `--checksum`:

* an object with a different size is copied, without reading anything;
* for objects with the same size the local file is hashed and compared with what S3 stores for the object: its additional checksum (see `--checksum-algorithm`), or its ETag when that is an MD5. Multipart objects are compared with the checksum of their parts, or with the multipart ETag, reproduced from the part sizes the server reports. Between two buckets no data is read, the checksums or ETags of the two objects are compared;
* the same content is skipped even when the source is newer, so `touch`ing a file does not upload it again.

    s5cmd sync --checksum dir/ s3://bucket/prefix/

The cost is that every local file that has the same size as its object is read in full, so syncing a large tree this way reads all of it, where the default strategy reads nothing. The hashing runs in the worker that handles the object, so it is as parallel as `--numworkers`. S3 is asked for the checksums of each such object with one extra `HEAD` request (and one per part for a multipart object whose content differs).

A multipart object is compared by splitting the local file in parts of `--part-size` (use the value the object was uploaded with when it is not the default). S3 reports the real part layout, so the comparison is exact there. Servers that do not (RustFS, for one) cannot tell, so when the part size gives the part count of the object, a mismatch is taken as a difference and the object is uploaded again. The worst case is one unneeded upload.

If an object cannot be compared (it is encrypted with KMS or a customer key and has no additional checksum, or it is a multipart object whose part layout cannot be reproduced) `s5cmd` falls back to the default size and modification time rule for that object and writes a `cannot compare the content` line to the debug log. Upload with `--checksum-algorithm` to make objects comparable. `--checksum` cannot be used with `--size-only`.

### Job summary

`cp`, `mv`, `sync` and `rm` accept `--summary-json <file>`. When the command ends, `s5cmd` writes a JSON file with what the job did. It is written whether the command succeeded or not, as long as the command got past argument validation. The normal output, including `--json`, is not changed.

    s5cmd sync --delete --summary-json summary.json dir/ s3://bucket/prefix/

```json
{
  "command": "sync",
  "started_at": "2026-11-06T10:00:00Z",
  "finished_at": "2026-11-06T10:00:12.5Z",
  "duration_seconds": 12.5,
  "success": true,
  "canceled": false,
  "copied":  {"count": 120, "bytes": 1048576000},
  "skipped": {"count": 880, "bytes": 5242880000},
  "failed":  {"count": 0, "bytes": 0},
  "deleted": {"count": 3, "bytes": 4096},
  "throughput_bytes_per_second": 83886080,
  "errors": []
}
```

* `copied` counts the objects transferred (uploaded, downloaded or copied), `skipped` the ones that were left alone (`--no-clobber`, `--if-size-differ`, objects that `sync` found up to date, Glacier objects with `--ignore-glacier-warnings`), `failed` the errors, and `deleted` the objects removed by `rm` or `sync --delete`.
* `bytes` are object sizes. The size of an object that `rm` is given by its exact name is not known without another request, so those count as 0 bytes (`cp` and `mv` of one S3 object by name do make that request when a summary is asked for); objects found with a wildcard, and objects deleted by `sync --delete`, have their size.
* `throughput_bytes_per_second` is the copied bytes over the whole duration of the command.
* `errors` has the first 100 error messages. `failed.count` is the number of all errors. If the command fails before it does any work (for example the bucket does not exist) the error is in the file too.
* `canceled` is `true` when the command was interrupted (for example with Ctrl-C). `success` is `false` then, and the interruption is not counted as a failure.
* The file is written to a temporary file and renamed. `s5cmd` checks before it starts that the file can be created, and fails right away if it cannot (missing directory, path is a directory). If it cannot be written at the end, the command fails with an error.
* Only the command that has the flag writes a file: `sync` does not pass it to the `cp` and `rm` commands it runs, and in a `run` file commands run in parallel and only one summary is collected at a time: the first command that carries the flag collects it, and a command with the flag that starts while another one is collecting gets no file of its own and a warning.

### Dry run
`--dry-run` flag will output what operations will be performed without actually
carrying out those operations.

    s3://bucket/pre/file1.gz
    ...
    s3://bucket/last.txt

running

    s5cmd --dry-run cp s3://bucket/pre/* s3://another-bucket/

will output

    cp s3://bucket/pre/file1.gz s3://another-bucket/file1.gz
    ...
    cp s3://bucket/pre/last.txt s3://anohter-bucket/last.txt

however, those copy operations will not be performed. It is displaying what
`s5cmd` will do when ran without `--dry-run`

Note that `--dry-run` can be used with any operation that has a side effect, i.e.,
cp, mv, rm, mb ...

### S3 ListObjects API Backward Compatibility

The `--use-list-objects-v1` flag will force using S3 ListObjectsV1 API. This
flag is useful for services that do not support ListObjectsV2 API.

```
s5cmd --use-list-objects-v1 ls s3://bucket/
```


### Shell auto-completion

Shell completion is supported for bash, pwsh (PowerShell) and zsh.

Run `s5cmd --install-completion` to obtain the appropriate auto-completion script for your shell, note that `install-completion` does not install the auto-completion but merely gives the instructions to install. The name is kept as it is for backward compatibility.

To actually enable auto-completion:
####  in bash and zsh:
 you should add auto-completion script to `.bashrc` and `.zshrc` file.
#### in pwsh:
you should save the autocompletion script to a file named `s5cmd.ps1` and add the full path of "s5cmd.ps1" file to profile file (which you can locate with `$profile`)


Finally, restart your shell to activate the changes.

> **Note**
The environment variable `SHELL` must be accurate for the autocompletion to function properly. That is it should point to `bash` binary in bash, to `zsh` binary in zsh and to `pwsh` binary in PowerShell.


> **Note**
The autocompletion is tested with following versions of the shells: \
***zsh*** 5.8.1 (x86_64-apple-darwin21.0) \
GNU ***bash***, version 5.1.16(1)-release (x86_64-apple-darwin21.1.0) \
***PowerShell*** 7.2.6

### Google Cloud Storage support

`s5cmd` supports S3 API compatible services, such as GCS, Minio or your favorite
object storage.

    s5cmd --endpoint-url https://storage.googleapis.com ls

or an alternative with environment variable

    S3_ENDPOINT_URL="https://storage.googleapis.com" s5cmd ls

    # or

    export S3_ENDPOINT_URL="https://storage.googleapis.com"
    s5cmd ls

all variants will return your GCS buckets.

`s5cmd` reads `.aws/credentials` to access Google Cloud Storage. Populate the `aws_access_key_id` and `aws_secret_access_key` fields in `.aws/credentials` with an HMAC key created using this [procedure](https://cloud.google.com/storage/docs/authentication/managing-hmackeys#create).

`s5cmd` will use virtual-host style bucket resolving for S3, S3 transfer
acceleration and GCS. If a custom endpoint is provided, it'll fallback to
path-style.

### Retry logic

`s5cmd` uses an exponential backoff retry mechanism for transient or potential
server-side throttling errors. Non-retriable errors, such as `invalid
credentials`, `authorization errors` etc, will not be retried. By default,
`s5cmd` will retry 10 times for up to a minute. Number of retries are adjustable
via `--retry-count` flag.

ℹ️ Enable debug level logging for displaying retryable errors.

### Integrity Verification
`s5cmd` verifies the integrity of files uploaded to Amazon S3 by checking the `Content-MD5` and `X-Amz-Content-Sha256` headers. These headers are added by the AWS SDK for both standard and multipart uploads.

* `Content-MD5` is a checksum of the file's contents, calculated using the `MD5` algorithm.
* `X-Amz-Content-Sha256` is a checksum of the file's contents, calculated using the `SHA256` algorithm.

If the checksums in these headers do not match the checksum of the file that was actually uploaded, then `s5cmd` will fail the upload. This helps to ensure that the file was not corrupted during transmission.

If the checksum calculated by S3 does not match the checksums provided in the `Content-MD5` and `X-Amz-Content-Sha256` headers, S3 will not store the object. Instead, it will return an error message to `s5cmd` with the error code `InvalidDigest` for an `MD5` mismatch or `XAmzContentSHA256Mismatch` for a `SHA256` mismatch.

| Error Code | Description |
|---|---|
| `InvalidDigest` | The checksum provided in the `Content-MD5` header does not match the checksum calculated by S3. |
| `XAmzContentSHA256Mismatch` | The checksum provided in the `X-Amz-Content-Sha256` header does not match the checksum calculated by S3. |

If `s5cmd` receives either of these error codes, it will not retry to upload the object again and exit code will be `1`.

If the `MD5` checksum mismatches, you will see an error like the one below.

    ERROR "cp file.log s3://bucket/file.log": InvalidDigest: The Content-MD5 you specified was invalid. status code: 400, request id: S3TR4P2E0A2K3JMH7, host id: XTeMYKd2KECOHWk5S

If the `SHA256` checksum mismatches, you will see an error like the one below.

    ERROR "cp file.log s3://bucket/file.log": XAmzContentSHA256Mismatch: The provided 'x-amz-content-sha256' header does not match what was computed. status code: 400, request id: S3TR4P2E0A2K3JMH7, host id: XTeMYKd2KECOHWk5S

`aws-cli` and `s5cmd` are both command-line tools that can be used to interact with Amazon S3. However, there are some differences between the two tools in terms of how they verify the integrity of data uploaded to S3.

* **Number of retries:** `aws-cli` will retry up to five times to upload a file, while `s5cmd` will not retry.
* **Checksums:** If you enable `Signature Version 4` in your `~/.aws/config` file, `aws-cli` will only check the `SHA256` checksum of a file  while `s5cmd` will check both the `MD5` and `SHA256` checksums.

#### End-to-end checksums on upload (`--checksum-algorithm`)

`Content-MD5` and `X-Amz-Content-Sha256` protect one request. With
`--checksum-algorithm` an upload also sends an additional checksum of the data,
which S3 verifies on arrival and stores with the object. It works with `cp`,
`mv` and `sync` when uploading from a local path to S3.

    s5cmd cp --checksum-algorithm CRC32C bigfile s3://bucket/
    s5cmd sync --checksum-algorithm SHA256 dir/ s3://bucket/prefix/

Supported algorithms are `CRC32C`, `CRC32`, `SHA256` and `SHA1`. `CRC64NVME` is
not supported, because the AWS SDK for Go v1 that `s5cmd` uses has no support
for it. The option is off by default and nothing changes without it.

The SDK does not compute these checksums for you, so `s5cmd` does. For an
upload in one request, the file is read once to compute the checksum and again to
send it. For a multipart upload every part is hashed by the worker that uploads
it, so the parts of a file are still hashed in parallel, and the checksums of
all parts are sent when the upload is completed. S3 then stores a checksum of the
part checksums (the value ends with `-<number of parts>`). The extra cost is
reading each file a second time (served from the page cache for files that fit in
memory) and the CPU time of the algorithm. `CRC32C` and `CRC32` are very cheap on
current CPUs, `SHA256` and `SHA1` cost more, see the numbers in the changelog.
`--checksum-algorithm` is refused for downloads and for copies between buckets,
where there is no upload from this host to protect.

The checksum is sent as a request header, computed before the request is
signed. That is why it works together with `--unsigned-payload` and
`--no-content-md5`, for single request and multipart uploads. With those two
options and `--checksum-algorithm` the body is still checked by S3 end to end,
which is not the case with the two options alone. The AWS SDK for Go v1 cannot
send trailing checksums (`aws-chunked` with a trailer), so the file is always
read once before it is sent.

#### Verifying downloads (`--verify`)

`cp`, `mv` and `sync` accept `--verify` for downloads. After an object is
downloaded, `s5cmd` compares the local file with what the object says about
itself, using the first of these that applies:

1. the additional checksum the object was uploaded with (`SHA256`, `SHA1`,
   `CRC32C`, `CRC32`), including the checksum of parts of a multipart object;
2. the ETag, when it is an MD5: an object uploaded in one request without KMS
   or customer key encryption, or a multipart object whose part sizes the server
   reports.

    s5cmd cp --verify "s3://bucket/data/*" dir/

If the local file does not match, the download fails with exit code `1`, the
temporary file is removed and nothing is left at the destination (an existing
file there is kept). With `mv` the source object is not deleted. If the object
has nothing that can be compared, for example it is encrypted with KMS and has
no additional checksum, or it is a multipart object without checksums on a
server that does not report part sizes, `s5cmd` prints a `warning: cannot verify`
line to stderr, exits with `0` and leaves the file in place: not being able to
verify is not the same as a bad download. The same goes for a multipart object on
a server that does not report the part layout when the checksum does not match
the parts of `--part-size`: use the part size of the upload, or the warning is
all you get. Use `--checksum-algorithm` when uploading to make sure objects can
be verified later.

With `--verify-strict` (which includes `--verify`) a download that cannot be
verified is treated like a bad one: the command exits with `1`, the temporary
file is removed, an existing destination is kept and `mv` does not delete the
source. Use it when a file must not be accepted unchecked, for example on a
server that does not report the part layout of multipart objects. Objects
that were uploaded with `--checksum-algorithm` can always be verified on AWS S3,
which reports the part layout. On a server that does not, a multipart object
with a composite checksum can only be checked against parts of `--part-size`:
if the upload used another part size the result is unknown, and
`--verify-strict` fails a good download. Pass the part size of the upload.

On servers that are not AWS S3, an ETag is not always an MD5. If a server
encrypts or transforms objects and still returns a 32 character hex ETag,
`s5cmd` cannot tell, so `--verify` fails a good download, and
`sync --checksum` copies the object again on every run. Upload with
`--checksum-algorithm`: the stored checksum is used before the ETag.

`--verify` reads every downloaded file once more, and asks S3 for the object
checksums with one extra `HEAD` request per object. For a multipart object
uploaded with checksums, one more request per part is made when the check on
equal sized parts does not match. The check is made against the object as it is
when the download finishes, so an object that is replaced during the download
fails the verification.

**Sources:**
- [AWS Go SDK](https://github.com/aws/aws-sdk-go/blob/b75b2a7b3cb40ece5774ed07dde44903481a2d4d/service/s3/customizations.go#L56)
- [AWS CLI Docs](https://docs.aws.amazon.com/cli/latest/topic/s3-faq.html)
- [AWS S3 Docs](https://aws.amazon.com/getting-started/hands-on/amazon-s3-with-additional-checksums/)

## Using wildcards

On some shells, like zsh, the `*` character gets treated as a file globbing
wildcard, which causes unexpected results for `s5cmd`. You might see an output
like:

```
zsh: no matches found
```

If that happens, you need to wrap your wildcard expression in single quotes, like:

```
s5cmd cp '*.gz' s3://bucket/
```

## Output

`s5cmd` supports both structured and unstructured outputs.
* unstructured output

```shell
$ s5cmd cp s3://bucket/testfile .

cp s3://bucket/testfile testfile
```

```shell
$ s5cmd cp --no-clobber s3://somebucket/file.txt file.txt

ERROR "cp s3://somebucket/file.txt file.txt": object already exists
```

* If `--json` flag is provided:

```json
{
    "operation": "cp",
    "success": true,
    "source": "s3://bucket/testfile",
    "destination": "testfile",
    "object": "[object]"
}
{
    "operation": "cp",
    "job": "cp s3://somebucket/file.txt file.txt",
    "error": "'cp s3://somebucket/file.txt file.txt': object already exists"
}
```

## Configuring Concurrency

### numworkers

`numworkers` is a global option that sets the size of the global worker pool. Default value of `numworkers` is [256](https://github.com/peak/s5cmd/blob/master/command/app.go#L18).
Commands such as `cp`, `select` and `run`, which can benefit from parallelism use this worker pool to execute tasks. A task can be an upload, a download or anything in a [`run` file](https://github.com/peak/s5cmd/blob/master/command/app.go#L18).

For example, if you are uploading 100 files to an S3 bucket and the `--numworkers` is set to 10, then `s5cmd` will limit the number of files concurrently uploaded to 10.

```
s5cmd --numworkers 10 cp '/Users/foo/bar/*' s3://mybucket/foo/bar/
```

### concurrency

`concurrency` is a `cp` command option. It sets the number of parts that will be uploaded or downloaded in parallel for a single file.
This parameter is used by the AWS Go SDK. Default value of `concurrency` is `5`.

`numworkers` and `concurrency` options can be used together:

```
s5cmd --numworkers 10 cp --concurrency 10 '/Users/foo/bar/*' s3://mybucket/foo/bar/
```

If you have a few, large files to download, setting `--numworkers` to a very high value will not affect download speed. In this scenario setting `--concurrency` to a higher value may have a better impact on the download speed.

## Maximum throughput

For v2.6.0 and later. The defaults already fill a fast LAN link. This section is for the cases where they do not. Replace `s3://bucket/prefix/` and `dir/` with your own paths. Global options (`--numworkers`, `--endpoint-url`, `--transport`, `--unsigned-payload`, `--no-content-md5`) go before the command, `--concurrency` and `--part-size` after it.

### Quick start

1. Install (Linux x86_64 shown). The other assets are `s5cmd_2.6.0_Linux-arm64.tar.gz`, `s5cmd_2.6.0_macOS-arm64.tar.gz` and `s5cmd_2.6.0_macOS-64bit.tar.gz`. Check the download against `s5cmd_checksums.txt` from the same release.

   ```shell
   curl -fsSLO https://github.com/gustcol/s5cmd/releases/download/v2.6.0/s5cmd_2.6.0_Linux-64bit.tar.gz && tar xzf s5cmd_2.6.0_Linux-64bit.tar.gz s5cmd && ./s5cmd version
   ```

2. Check the host. This only reads limits and sysctls. Use your own link speed (Gbit/s) and round trip time (ms). Fix any `FAIL` first.

   ```shell
   curl -fsSLO https://raw.githubusercontent.com/gustcol/s5cmd/master/scripts/check-host.sh && sh check-host.sh --numworkers 256 --concurrency 16 --bandwidth 10 --rtt 20
   ```

3. Pick your recipe: [many small files](#many-small-files), [large files](#a-few-very-large-files), [mixed](#mixed-workloads), [bucket to bucket](#copy-between-two-buckets), [sync](#sync-a-large-tree), [high latency](#high-latency-cross-region-wan), [TLS](#tls-endpoint-fastest), [verified download](#download-and-verify), [non-AWS server](#server-that-is-not-aws-minio-ceph-rgw-rustfs).

### Commands

#### Many small files

A small file is one request, so only `--numworkers` matters. Raise it when latency is high, lower it for a small server.

```shell
s5cmd --numworkers 256 cp 'dir/*' s3://bucket/prefix/
```

#### A few very large files

`--concurrency` is the number of parts in flight. Upload scaled up to 16 in our test, and 1 was very slow.

```shell
s5cmd --numworkers 4 cp --concurrency 16 --part-size 50 dir/big.bin s3://bucket/prefix/
```

For a download, keep the default, which was the fastest in our test (1.34 s with 5 against 1.84 s with 16). Links with more latency may need more.

```shell
s5cmd cp s3://bucket/prefix/big.bin dir/
```

#### Mixed workloads

Keep `--numworkers` x `--concurrency` at 2048 or less, the size of the idle connection pool.

```shell
s5cmd --numworkers 128 cp --concurrency 16 --part-size 50 'dir/*' s3://bucket/prefix/
```

#### Copy between two buckets

This is one server-side `CopyObject` per object, so only the number of objects per second matters.

```shell
s5cmd --numworkers 512 cp 's3://source-bucket/prefix/*' s3://bucket/prefix/
```

#### Sync a large tree

`sync` lists both sides first, so the server's listing speed sets the time.

```shell
s5cmd --numworkers 512 sync dir/ s3://bucket/prefix/
```

#### High latency (cross-region, WAN)

Each worker waits a round trip per file, so use more workers.

```shell
s5cmd --numworkers 1024 cp --concurrency 16 --part-size 50 'dir/*' s3://bucket/prefix/
```

#### TLS endpoint, fastest

Skips the body hashing (75% of client CPU in a 4 GiB upload profile), and `CRC32C` keeps an end-to-end check. Read [Upload options](#upload-options---unsigned-payload-and---no-content-md5) for the trade-off first.

```shell
s5cmd --unsigned-payload --no-content-md5 cp --checksum-algorithm CRC32C --concurrency 16 --part-size 50 'dir/*' s3://bucket/prefix/
```

#### Download and verify

Checks each file against its object and writes a job summary.

```shell
s5cmd cp --verify --summary-json summary.json 's3://bucket/prefix/*' dir/
```

#### Server that is not AWS (MinIO, Ceph RGW, RustFS)

Use the defaults first, with `--endpoint-url`. A small server may saturate with fewer workers, and then extra workers only queue. Try lower and higher `--numworkers` and keep what is fastest. HTTP/1.1 is the default and the fastest, see [TLS and HTTP protocol options](#tls-and-http-protocol-options) for `--transport http2`.

```shell
s5cmd --endpoint-url https://s3.internal:9000 cp 'dir/*' s3://bucket/prefix/
```

Worker counts above 256 and `--concurrency 16` in the recipes are starting points. Only the numbers in the next section were measured.

### What we measured

Setup unless noted: plain HTTP, RustFS on 8 CPU cores and `s5cmd` on 8 other cores of the same machine, data on tmpfs, median of 3. A small, fast server: read the shape, not the values.

- One 4 GiB file, 50 MiB parts, upload: 32.5 s with `--concurrency 1`, 6.93 s with 5, 3.99 s with 16, 4.01 s with 32. 200 MiB parts were not faster. With 8 MiB parts and 16 or 32 parts in flight, 6 of 13 uploads failed or took 169 to 207 s (none in 12 runs with 50 or 200 MiB parts), so keep `--part-size` at 50 or more.
- 20,000 files of 64 KiB, upload: 8.0 s with 4 workers, 4.8 s with 16, 5.3 s with 256 and 1024. Download took 15 to 17 s at every worker count, bound by listing: `ls` of the 20,000 objects took 12.9 s, and a `sync` with nothing to copy 12.8 s.
- Latency, 2,000 files of 64 KiB over a LAN with added delay (an upstream build), 16 against 256 workers, upload: 0.73 s and 0.78 s at 0 ms, 4.75 s and 0.87 s at 20 ms, 16.5 s and 1.80 s at 80 ms.
- TLS options and HTTP/2: see the numbers in [Upload options](#upload-options---unsigned-payload-and---no-content-md5), [End-to-end checksums on upload](#end-to-end-checksums-on-upload---checksum-algorithm) and [`--transport-conns` and HTTP/2 throughput](#--transport-conns-and-http2-throughput).

### Why: connections, memory, descriptors

- **Connections.** `--numworkers` (default 256) files are in flight, and a file larger than `--part-size` (default 50 MiB) uses up to `--concurrency` (default 5) connections. So at most `--numworkers` x `--concurrency` connections, 1280 by default. See [Configuring Concurrency](#configuring-concurrency).
- **Memory.** Uploads from a file keep no part buffers: 34 MiB at the peak for a 4 GiB upload. Uploads from stdin (`s5cmd pipe`) hold `--concurrency + 1` buffers of `--part-size`: 334 MiB measured with the defaults. Downloads: 29 MiB. The base grows with workers: 30 to 42 MiB with 4, 59 to 76 MiB with 256, 115 to 147 MiB with 1024.
- **File descriptors.** Each connection and each local file in flight needs one: 1664 with the defaults, more than the usual soft limit of 1024. On Linux the soft limit is raised at startup to the hard limit (we saw hard limits of 512, 4096, 100000 and 1048576 give soft limits of 511, 4096, 99999 and 1048575), so raise the hard limit (`LimitNOFILE=`, `docker run --ulimit nofile=N:N`, `/etc/security/limits.conf`). v2.4.0 added a fallback to 65536 at most, see the [changelog](./CHANGELOG.md).
- **Long links.** One TCP stream cannot go faster than its window divided by the round trip time, so the buffers (`tcp_rmem`, `tcp_wmem`) must cover the bandwidth-delay product, 95 MiB for 10 Gbit/s and 80 ms. The script checks this. We did not measure a single large file over a real long link.

### `scripts/check-host.sh`

```shell
scripts/check-host.sh [--numworkers N] [--concurrency N] [--part-size MiB] [--bandwidth Gbit] [--rtt ms] [--streams N]
```

It only reads `ulimit`, `/proc` and `sysctl`, never changes anything, and explains each threshold in a comment with its source. It checks open files, ephemeral ports, `tcp_tw_reuse`, socket buffers (with `--bandwidth` and `--rtt`), congestion control, free memory and CPU count. On macOS it checks what applies and skips the rest. It ends with a suggested command: `--concurrency` lowered if stdin uploads do not fit in memory, `--numworkers` lowered to fit the open file limit. It never lowers `--part-size` (8 MiB parts stalled in our tests). It exits with 1 if anything is `FAIL`. A real run in a container started with `--ulimit nofile=512:512` (some lines trimmed):

```
$ scripts/check-host.sh --bandwidth 10 --rtt 80
Settings: numworkers=256 concurrency=5 part-size=50 MiB streams=1 bandwidth=10 Gbit/s rtt=80 ms

FAIL open-files: soft 512, hard 512, effective after startup: 512, needed: 1664
     fix: raise the hard limit: ulimit -n 1664 (shell), LimitNOFILE=1664 (systemd unit), ...
PASS ephemeral-ports: net.ipv4.ip_local_port_range 32768 60999 = 28232 ports, needed: 1280 (x2 headroom: 2560)
WARN tcp_rmem: max 6.0 MiB, needed 38.1 MiB
     fix: sysctl -w net.ipv4.tcp_rmem="4096 131072 40000000"
PASS memory: available 23322 MiB, estimated need 374 MiB (74 base + 1 stdin upload(s) x 50 MiB x 6 buffers)

Suggested command for these settings:
  (--numworkers lowered from 256 to 64 to fit the open file limit)
  s5cmd --numworkers 64 cp --concurrency 5 --part-size 50 SOURCE DESTINATION

1 FAIL, 2 WARN
```

The buffer sizes and the factor of 2 on the receive side are rules of thumb, not kernel constants. A clean result means this machine is not the limit, not that the transfer will be fast: the script does not know the server, a proxy or a rate limit.

### How to measure

- `time s5cmd ...` gives the wall time and client CPU. High CPU means the client is the limit (hashing, TLS); low CPU means the network or the server.
- `--summary-json FILE` on `cp`, `mv`, `sync` and `rm` writes counts, bytes, duration and `throughput_bytes_per_second` ([Job summary](#job-summary)). `--stat` counts commands, not files: one wildcard `cp` of 20,000 files is 1.
- [`benchmark/concurrency_matrix.sh`](benchmark/concurrency_matrix.sh) runs a matrix of `--numworkers` and `--concurrency` and prints time, throughput and peak memory. [`benchmark/bench.py`](benchmark/bench.py) compares two builds, see the [benchmark readme](benchmark/README.md).
- Change one thing at a time and take the median of at least 3 runs.

## Benchmarks
Some benchmarks regarding the performance of `s5cmd` are introduced below. For more
details refer to this [post](https://medium.com/@joshua_robinson/s5cmd-for-high-performance-object-storage-7071352cc09d)
which is the source of the benchmarks to be presented.

*Upload/download of single large file*

<img src="./doc/benchmark1.png" alt="get/put performance graph" height="75%" width="75%">

*Uploading large number of small-sized files*

<img src="./doc/benchmark2.png" alt="multi-object upload performance graph" height="75%" width="75%">

*Performance comparison on different hardware*

<img src="./doc/benchmark3.png" alt="s3 upload speed graph" height="75%" width="75%">

*So, where does all this speed come from?*

There are mainly two reasons for this:
- It is written in Go, a statically compiled language designed to make development
of concurrent systems easy and make full utilization of multi-core processors.
- *Parallelization.* `s5cmd` starts out with concurrent worker pools and parallelizes
workloads as much as possible while trying to achieve maximum throughput.

## performance regression tests

[`bench.py`](benchmark/bench.py) script can be used to compare performance of two different s5cmd builds. Refer to this [readme](benchmark/README.md) file for further details.

# Advanced Usage

Some of the advanced usage patterns provided below are inspired by the following [article](https://medium.com/@joshua_robinson/s5cmd-hits-v1-0-and-intro-to-advanced-usage-37ad02f7e895) (thank you! [@joshuarobinson](https://github.com/joshuarobinson))

## Integrate s5cmd operations with Unix commands
Assume we have a set of objects on S3, and we would like to list them in sorted fashion according to object names.

    $ s5cmd ls s3://bucket/reports/ | sort -k 4
    2020/08/17 09:34:33              1364 antalya.csv
    2020/08/17 09:34:33                 0 batman.csv
    2020/08/17 09:34:33             23114 istanbul.csv
    2020/08/17 09:34:33             26154 izmir.csv
    2020/08/17 09:34:33               112 samsun.csv
    2020/08/17 09:34:33             12552 van.csv

For a more practical scenario, let's say we have an [avocado prices](https://www.kaggle.com/neuromusic/avocado-prices) dataset, and we would like to take a peek at the few lines of the data by fetching only the necessary bytes.

    $ s5cmd cat s3://bucket/avocado.csv.gz | gunzip | xsv slice --len 5 | xsv table
        Date        AveragePrice  Total Volume  4046     4225       4770   Total Bags  Small Bags  Large Bags  XLarge Bags  type          year  region
    0   2015-12-27  1.33          64236.62      1036.74  54454.85   48.16  8696.87     8603.62     93.25       0.0          conventional  2015  Albany
    1   2015-12-20  1.35          54876.98      674.28   44638.81   58.33  9505.56     9408.07     97.49       0.0          conventional  2015  Albany
    2   2015-12-13  0.93          118220.22     794.7    109149.67  130.5  8145.35     8042.21     103.14      0.0          conventional  2015  Albany
    3   2015-12-06  1.08          78992.15      1132.0   71976.41   72.58  5811.16     5677.4      133.76      0.0          conventional  2015  Albany
    4   2015-11-29  1.28          51039.6       941.48   43838.39   75.78  6183.95     5986.26     197.69      0.0          conventional  2015  Albany


## Beast Mode s5cmd

`s5cmd` allows to pass in some file, containing list of operations to be performed, as an argument to the `run` command as illustrated in the [above](./README.md#L293) example. Alternatively, one can pipe in commands into
the `run:`

    BUCKET=s5cmd-test; s5cmd ls "s3://$BUCKET/*test" | grep -v DIR | awk ‘{print $NF}’
    | xargs -I {} echo “cp s3://$BUCKET/{} /local/directory/” | s5cmd run

The above command performs two `s5cmd` invocations; first, searches for files with *test* suffix and then creates a *copy to local directory* command for each matching file and finally, pipes in those into the ` run.`

Let's examine another usage instance, where we migrate files older than
30 days to a cloud object storage:

    find /mnt/joshua/nachos/ -type f -mtime +30 | awk '{print "mv "$1" s3://joshuarobinson/backup/"$1}'
    | s5cmd run

It is worth to mention that, `run` command should not be considered as a *silver bullet* for all operations. For example, assume we want to remove the following objects:

    s3://bucket/prefix/2020/03/object1.gz
    s3://bucket/prefix/2020/04/object1.gz
    ...
    s3://bucket/prefix/2020/09/object77.gz

Rather than executing

    rm s3://bucket/prefix/2020/03/object1.gz
    rm s3://bucket/prefix/2020/04/object1.gz
    ...
    rm s3://bucket/prefix/2020/09/object77.gz

with `run` command, it is better to just use

    rm 's3://bucket/prefix/2020/0*/object*.gz'

the latter sends single delete request per thousand objects, whereas using the former approach
sends a separate delete request for each subcommand provided to `run.` Thus, there can be a
significant runtime difference between those two approaches.

# Disclaimer

`s5cmd` does not aim for or guarantee compatibility with `aws-cli`. Any similarities in commands or flags are coincidental and should not be interpreted as intentional compatibility.

# LICENSE

MIT. See [LICENSE](https://github.com/peak/s5cmd/blob/master/LICENSE).
