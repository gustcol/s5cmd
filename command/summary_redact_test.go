package command

import (
	"errors"
	"strings"
	"testing"
	"time"
)

// the error of the command itself, which is added when nothing was counted,
// must be redacted like the errors of single objects.
func TestSummaryReportRedactsCommandError(t *testing.T) {
	s := &jobSummary{command: "cp", startedAt: time.Now()}
	report := s.report(time.Now(), errors.New(`Get "http://host/k?X-Amz-Signature=fakesignature&X-Amz-Security-Token=faketoken": EOF`))

	if len(report.Errors) != 1 {
		t.Fatalf("errors: %v", report.Errors)
	}
	for _, leak := range []string{"fakesignature", "faketoken"} {
		if strings.Contains(report.Errors[0], leak) {
			t.Errorf("%q in the summary: %v", leak, report.Errors[0])
		}
	}
}
