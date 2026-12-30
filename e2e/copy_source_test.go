package e2e

import (
	"fmt"
	"io"
	"testing"

	"github.com/aws/aws-sdk-go/aws"
	"github.com/aws/aws-sdk-go/service/s3"
	"gotest.tools/v3/assert"
	"gotest.tools/v3/icmd"
)

// A server-side copy names its source in a header. A space written as "+"
// there is read as "+", which is another object.
func TestServerSideCopyOfKeysThatNeedEncoding(t *testing.T) {
	t.Parallel()

	keys := []string{"a b", "a  b", "p%41", "a%20b", "q?x", "h#x", "m&n", "uni é", "semi;=,@$:x", "plus + space"}
	twins := map[string]string{"a b": "a+b", "a  b": "a++b", "uni é": "uni+é", "plus + space": "plus+++space"}

	for _, op := range []string{"cp", "mv"} {
		for i, key := range keys {
			op, key, i := op, key, i
			t.Run(fmt.Sprintf("%v %v", op, key), func(t *testing.T) {
				t.Parallel()

				s3client, s5cmd := setup(t)
				bucket := s3BucketFromTestNameWithPrefix(t, fmt.Sprintf("src%v-%v", i, op))
				createBucket(t, s3client, bucket)
				putFile(t, s3client, bucket, "in/"+key, "right")
				if twin, ok := twins[key]; ok {
					putFile(t, s3client, bucket, "in/"+twin, "wrong")
				}

				cmd := s5cmd(op, "--raw", fmt.Sprintf("s3://%v/in/%v", bucket, key), fmt.Sprintf("s3://%v/out/%v", bucket, key))
				runBounded(cmd).Assert(t, icmd.Success)

				object, err := s3client.GetObject(&s3.GetObjectInput{Bucket: aws.String(bucket), Key: aws.String("out/" + key)})
				assert.NilError(t, err)
				defer object.Body.Close()
				body, err := io.ReadAll(object.Body)
				assert.NilError(t, err)
				assert.Equal(t, string(body), "right")
			})
		}
	}
}
