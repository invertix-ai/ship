package power

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
)

// fakeEC2 serves the EC2 Query API for one instance: start and stop move it to
// pending/stopping, and the next describe settles it.
type fakeEC2 struct {
	mu            sync.Mutex
	state         string
	starts, stops int
	signed        bool
}

func (f *fakeEC2) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	f.mu.Lock()
	defer f.mu.Unlock()
	f.signed = strings.HasPrefix(r.Header.Get("Authorization"), "AWS4-HMAC-SHA256 Credential=AKIDTEST/")
	if r.Form.Get("InstanceId.1") != "i-123" || r.Form.Get("Version") != ec2APIVersion {
		w.WriteHeader(400)
		fmt.Fprint(w, `<Response><Errors><Error><Code>InvalidInstanceID.NotFound</Code><Message>nope</Message></Error></Errors></Response>`)
		return
	}
	switch r.Form.Get("Action") {
	case "DescribeInstances":
		st := f.state
		switch f.state {
		case "stopping":
			f.state = "stopped"
		case "pending":
			f.state = "running"
		}
		fmt.Fprintf(w, `<DescribeInstancesResponse xmlns="http://ec2.amazonaws.com/doc/2016-11-15/"><reservationSet><item><instancesSet><item><instanceId>i-123</instanceId><instanceState><code>0</code><name>%s</name></instanceState></item></instancesSet></item></reservationSet></DescribeInstancesResponse>`, st)
	case "StartInstances":
		f.starts++
		f.state = "pending"
		fmt.Fprint(w, `<StartInstancesResponse/>`)
	case "StopInstances":
		f.stops++
		f.state = "stopping"
		fmt.Fprint(w, `<StopInstancesResponse/>`)
	}
}

func TestEC2(t *testing.T) {
	ctx := context.Background()
	f := &fakeEC2{state: "running"}
	srv := httptest.NewServer(f)
	defer srv.Close()
	e := &EC2{ID: "i-123", Region: "us-east-1", Endpoint: srv.URL, hc: srv.Client(), poll: time.Millisecond,
		creds: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) {
			return aws.Credentials{AccessKeyID: "AKIDTEST", SecretAccessKey: "secret"}, nil
		})}

	if err := e.PowerOn(ctx); err != nil || f.starts != 0 {
		t.Fatalf("running: starts %d, %v", f.starts, err)
	}
	if !f.signed {
		t.Fatal("request not signed with SigV4")
	}
	if err := e.PowerOff(ctx); err != nil || f.stops != 1 {
		t.Fatalf("stop: stops %d, %v", f.stops, err)
	}
	// Still stopping: PowerOn waits for stopped, then starts.
	if err := e.PowerOn(ctx); err != nil || f.starts != 1 {
		t.Fatalf("start after stop: starts %d, %v", f.starts, err)
	}
	if err := e.PowerOn(ctx); err != nil || f.starts != 1 {
		t.Fatalf("pending: starts %d, %v", f.starts, err)
	}
	f.state = "stopped"
	if err := e.PowerOff(ctx); err != nil || f.stops != 1 {
		t.Fatalf("already stopped: stops %d, %v", f.stops, err)
	}
	f.state = "terminated"
	if err := e.PowerOn(ctx); err == nil {
		t.Fatal("started a terminated instance")
	}
	e.ID = "i-other"
	if err := e.PowerOff(ctx); err == nil || !strings.Contains(err.Error(), "InvalidInstanceID.NotFound") {
		t.Fatalf("want the EC2 error code, got %v", err)
	}
}
func TestCommand(t *testing.T) {
	ctx := context.Background()
	mark := filepath.Join(t.TempDir(), "on")
	c := &Command{On: "touch " + mark, Off: "rm " + mark}
	if err := c.PowerOn(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mark); err != nil {
		t.Fatal(err)
	}
	if err := c.PowerOff(ctx); err != nil {
		t.Fatal(err)
	}
	if err := c.PowerOff(ctx); err == nil {
		t.Fatal("want the failing command's error")
	}
}
