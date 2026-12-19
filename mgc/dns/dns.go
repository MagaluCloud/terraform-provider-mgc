package dns

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	clientSDK "github.com/MagaluCloud/mgc-sdk-go/client"
	dnsSDK "github.com/MagaluCloud/mgc-sdk-go/dns"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/utils"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	pollInterval     = 5 * time.Second
	operationTimeout = 15 * time.Minute

	experimentalNotice = "~> **Experimental:** Managed DNS is in preview, and its API may change before general availability.\n\n"
)

func GetResources() []func() resource.Resource {
	return []func() resource.Resource{
		NewDomainResource,
		NewRecordResource,
	}
}

func newDNSClient(dataConfig utils.DataConfig) *dnsSDK.DNSClient {
	return dnsSDK.New(dataConfig.CoreFor(utils.ServiceDNS))
}

func isNotFound(err error) bool {
	var httpErr *clientSDK.HTTPError
	return errors.As(err, &httpErr) && httpErr.StatusCode == http.StatusNotFound
}

// waitReady polls until the operation is READY and stops at once when it is FAILED.
func waitReady(ctx context.Context, interval, timeout time.Duration, poll func() (dnsSDK.OperationStatus, error)) error {
	deadline := time.Now().Add(timeout)
	for {
		status, err := poll()
		if err != nil {
			return err
		}
		switch status {
		case dnsSDK.OperationStatusReady:
			return nil
		case dnsSDK.OperationStatusFailed:
			return fmt.Errorf("the operation ended with status %s", status)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timeout after %s waiting for status %s; last status: %s", timeout, dnsSDK.OperationStatusReady, status)
		}
		if err := sleep(ctx, interval); err != nil {
			return err
		}
	}
}

// waitGone polls until the resource answers 404.
func waitGone(ctx context.Context, interval, timeout time.Duration, poll func() error) error {
	deadline := time.Now().Add(timeout)
	for {
		err := poll()
		if isNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("timeout after %s waiting for the deletion", timeout)
		}
		if err := sleep(ctx, interval); err != nil {
			return err
		}
	}
}

func sleep(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// optionalString maps the "" the API returns for a value not known yet to null.
func optionalString(s string) types.String {
	if s == "" {
		return types.StringNull()
	}
	return types.StringValue(s)
}

func waitErrorDetail(err error) string {
	_, detail := utils.ParseSDKError(err)
	return detail
}
