// Package power turns node hosts on and off for on-demand nodes (core.OnDemandNode).
package power

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	v4 "github.com/aws/aws-sdk-go-v2/aws/signer/v4"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"

	"github.com/invertix-ai/ship/internal/config"
)

// Power matches core.Power.
type Power interface {
	PowerOn(ctx context.Context) error
	PowerOff(ctx context.Context) error
}

// New builds the Power of an onDemand config entry.
func New(ctx context.Context, od *config.OnDemand) (Power, error) {
	switch od.Provider {
	case "command":
		return &Command{On: od.PowerOn, Off: od.PowerOff}, nil
	case "ec2":
		return NewEC2(ctx, od.InstanceID, od.Region)
	}
	return nil, fmt.Errorf("unknown power provider %q", od.Provider)
}

// Command runs shell commands (for example the API of another cloud via its CLI).
type Command struct {
	On, Off string
}

func (c *Command) PowerOn(ctx context.Context) error  { return run(ctx, c.On) }
func (c *Command) PowerOff(ctx context.Context) error { return run(ctx, c.Off) }

func run(ctx context.Context, cmd string) error {
	var out bytes.Buffer
	x := exec.CommandContext(ctx, "sh", "-c", cmd)
	x.Stdout, x.Stderr = &out, &out
	if err := x.Run(); err != nil {
		msg := strings.TrimSpace(out.String())
		if len(msg) > 500 {
			msg = msg[len(msg)-500:]
		}
		return fmt.Errorf("%w: %s", err, msg)
	}
	return nil
}

// EC2 starts and stops one EC2 instance. Stop keeps EBS volumes and the private IP.
//
// It speaks the EC2 Query API directly (three actions) with credentials from the AWS SDK's
// default chain, instead of linking the EC2 SDK, which would more than double the binary.
type EC2 struct {
	ID       string
	Region   string
	Endpoint string // default https://ec2.<region>.amazonaws.com
	creds    aws.CredentialsProvider
	hc       *http.Client
	poll     time.Duration
}

// NewEC2 uses the default AWS credential chain (instance role, env, shared config).
func NewEC2(ctx context.Context, instanceID, region string) (*EC2, error) {
	var opts []func(*awsconfig.LoadOptions) error
	if region != "" {
		opts = append(opts, awsconfig.WithRegion(region))
	}
	cfg, err := awsconfig.LoadDefaultConfig(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("aws config: %w", err)
	}
	if cfg.Region == "" {
		return nil, errors.New("aws region unknown: set onDemand.region")
	}
	return &EC2{ID: instanceID, Region: cfg.Region, creds: cfg.Credentials,
		hc: &http.Client{Timeout: 30 * time.Second}, poll: 3 * time.Second}, nil
}

const ec2APIVersion = "2016-11-15"

type ec2Error struct {
	Errors []struct {
		Code    string `xml:"Code"`
		Message string `xml:"Message"`
	} `xml:"Errors>Error"`
}

// call runs one EC2 Query API action and decodes the XML answer into out.
func (e *EC2) call(ctx context.Context, action string, out any) error {
	form := url.Values{"Action": {action}, "Version": {ec2APIVersion}, "InstanceId.1": {e.ID}}
	body := form.Encode()
	ep := e.Endpoint
	if ep == "" {
		ep = "https://ec2." + e.Region + ".amazonaws.com"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, ep+"/", strings.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded; charset=utf-8")
	if e.creds != nil {
		cr, err := e.creds.Retrieve(ctx)
		if err != nil {
			return fmt.Errorf("aws credentials: %w", err)
		}
		sum := sha256.Sum256([]byte(body))
		if err := v4.NewSigner().SignHTTP(ctx, cr, req, hex.EncodeToString(sum[:]), "ec2", e.Region, time.Now()); err != nil {
			return err
		}
	}
	resp, err := e.hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		var ee ec2Error
		if xml.Unmarshal(b, &ee) == nil && len(ee.Errors) > 0 {
			return fmt.Errorf("ec2 %s: %s: %s", action, ee.Errors[0].Code, ee.Errors[0].Message)
		}
		return fmt.Errorf("ec2 %s: HTTP %d", action, resp.StatusCode)
	}
	if out == nil {
		return nil
	}
	return xml.Unmarshal(b, out)
}

type describeOut struct {
	States []string `xml:"reservationSet>item>instancesSet>item>instanceState>name"`
}

func (e *EC2) state(ctx context.Context) (string, error) {
	var out describeOut
	if err := e.call(ctx, "DescribeInstances", &out); err != nil {
		return "", err
	}
	if len(out.States) == 0 {
		return "", fmt.Errorf("instance %s not found", e.ID)
	}
	return out.States[0], nil
}

// PowerOn starts the instance, first waiting out a stop in progress (EC2 refuses to start
// a stopping instance).
func (e *EC2) PowerOn(ctx context.Context) error {
	for {
		st, err := e.state(ctx)
		if err != nil {
			return err
		}
		switch st {
		case "running", "pending":
			return nil
		case "stopped":
			return e.call(ctx, "StartInstances", nil)
		case "terminated", "shutting-down":
			return fmt.Errorf("instance %s is %s", e.ID, st)
		}
		// stopping
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(e.poll):
		}
	}
}

// PowerOff stops the instance (no-op when it is already stopped or stopping).
func (e *EC2) PowerOff(ctx context.Context) error {
	st, err := e.state(ctx)
	if err != nil {
		return err
	}
	switch st {
	case "stopped", "stopping":
		return nil
	case "terminated", "shutting-down":
		return errors.New("instance " + e.ID + " is " + st)
	}
	return e.call(ctx, "StopInstances", nil)
}
