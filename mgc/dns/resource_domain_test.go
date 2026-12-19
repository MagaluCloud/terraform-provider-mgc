package dns

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"

	dnsSDK "github.com/MagaluCloud/mgc-sdk-go/dns"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/mocks"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/testutils"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/hashicorp/terraform-plugin-go/tftypes"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func emptyState(ctx context.Context, s schema.Schema) tfsdk.State {
	objectType := s.Type().TerraformType(ctx).(tftypes.Object)

	attributes := make(map[string]tftypes.Value, len(objectType.AttributeTypes))
	for name, attributeType := range objectType.AttributeTypes {
		attributes[name] = tftypes.NewValue(attributeType, nil)
	}

	return tfsdk.State{Schema: s, Raw: tftypes.NewValue(objectType, attributes)}
}

func stringList(values ...string) types.List {
	elements := make([]attr.Value, 0, len(values))
	for _, v := range values {
		elements = append(elements, types.StringValue(v))
	}
	return types.ListValueMust(types.StringType, elements)
}

func newTestDomainResource(t *testing.T, svc dnsSDK.DomainService) (*domainResource, schema.Schema) {
	t.Helper()

	r := &domainResource{domains: svc}
	return r, testutils.GetResourceTestSchema(t, r).Schema
}

func readyDomain() *dnsSDK.Domain {
	return &dnsSDK.Domain{
		DomainID:    "domain-1",
		DomainName:  "backend.acme.corp",
		VpcID:       "vpc-1",
		Status:      dnsSDK.OperationStatusReady,
		Nameservers: []string{"ns1.mgc.internal", "ns2.mgc.internal"},
		CreatedAt:   "2026-08-31T10:00:00Z",
		UpdatedAt:   "2026-08-31T10:05:00Z",
	}
}

func domainState() domainResourceModel {
	return domainResourceModel{
		ID:          types.StringValue("domain-1"),
		DomainName:  types.StringValue("backend.acme.corp"),
		VpcID:       types.StringValue("vpc-1"),
		Status:      types.StringValue("READY"),
		Nameservers: stringList("ns1.mgc.internal", "ns2.mgc.internal"),
		CreatedAt:   types.StringValue("2026-08-31T10:00:00Z"),
		UpdatedAt:   types.StringValue("2026-08-31T10:05:00Z"),
	}
}

func domainPlan() domainResourceModel {
	return domainResourceModel{
		ID:          types.StringUnknown(),
		DomainName:  types.StringValue("backend.acme.corp"),
		VpcID:       types.StringValue("vpc-1"),
		Status:      types.StringUnknown(),
		Nameservers: types.ListUnknown(types.StringType),
		CreatedAt:   types.StringUnknown(),
		UpdatedAt:   types.StringUnknown(),
	}
}

func TestDomainResourceMetadata(t *testing.T) {
	t.Parallel()

	resp := &resource.MetadataResponse{}
	NewDomainResource().Metadata(context.Background(), resource.MetadataRequest{ProviderTypeName: "mgc"}, resp)

	assert.Equal(t, "mgc_dns_domain", resp.TypeName)
}

func TestDomainResourceSchema(t *testing.T) {
	t.Parallel()

	_, s := newTestDomainResource(t, nil)

	for _, name := range []string{"domain_name", "vpc_id"} {
		attribute := s.Attributes[name].(schema.StringAttribute)
		assert.True(t, attribute.Required, name)
		assert.NotEmpty(t, attribute.PlanModifiers, "the API has no update, so %s replaces the domain", name)
	}
	for _, name := range []string{"id", "status", "nameservers", "created_at", "updated_at"} {
		assert.True(t, s.Attributes[name].IsComputed(), name)
	}
}

func TestDomainNameValidator(t *testing.T) {
	t.Parallel()

	tests := []struct {
		value string
		valid bool
	}{
		{value: "backend.acme.corp", valid: true},
		{value: "acme", valid: true},
		{value: "my-app.internal", valid: true},
		{value: "backend.acme.corp.", valid: false},
		{value: "Backend.acme.corp", valid: false},
		{value: "-acme.corp", valid: false},
		{value: "acme..corp", valid: false},
		{value: label(63) + ".corp", valid: true},
		{value: label(64) + ".corp", valid: false},
		{value: label(63) + "." + label(63) + "." + label(63) + "." + label(61), valid: true},
		{value: label(63) + "." + label(63) + "." + label(63) + "." + label(62), valid: false},
	}

	_, s := newTestDomainResource(t, nil)

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%.40s (%d chars)", tt.value, len(tt.value)), func(t *testing.T) {
			t.Parallel()
			resp := validateString(s, "domain_name", tt.value)
			assert.Equal(t, !tt.valid, resp.Diagnostics.HasError(), "%s: %v", tt.value, resp.Diagnostics)
		})
	}
}

func TestDomainVpcIDRejectsEmpty(t *testing.T) {
	t.Parallel()

	_, s := newTestDomainResource(t, nil)

	assert.True(t, validateString(s, "vpc_id", "").Diagnostics.HasError(), "an empty vpc_id has to fail in the plan, not in the apply")
	assert.False(t, validateString(s, "vpc_id", "vpc-1").Diagnostics.HasError())
}

// label returns a DNS label of n characters.
func label(n int) string {
	return strings.Repeat("a", n)
}

// validateString runs every validator of a string attribute against value.
func validateString(s schema.Schema, attribute, value string) *validator.StringResponse {
	resp := &validator.StringResponse{}
	for _, v := range s.Attributes[attribute].(schema.StringAttribute).Validators {
		v.ValidateString(context.Background(), validator.StringRequest{
			Path:        path.Root(attribute),
			ConfigValue: types.StringValue(value),
		}, resp)
	}
	return resp
}

func TestFlattenDomain(t *testing.T) {
	t.Parallel()

	t.Run("ready domain", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, domainState(), flattenDomain(domainPlan(), *readyDomain()))
	})

	t.Run("trailing dot from the api does not change the name", func(t *testing.T) {
		t.Parallel()
		d := readyDomain()
		d.DomainName = "backend.acme.corp."
		assert.Equal(t, "backend.acme.corp", flattenDomain(domainPlan(), *d).DomainName.ValueString())
	})

	t.Run("unknown timestamps and no nameservers yet", func(t *testing.T) {
		t.Parallel()
		d := readyDomain()
		d.Status = dnsSDK.OperationStatusPending
		d.Nameservers = []string{}
		d.CreatedAt = ""
		d.UpdatedAt = ""

		got := flattenDomain(domainPlan(), *d)
		assert.True(t, got.CreatedAt.IsNull())
		assert.True(t, got.UpdatedAt.IsNull())
		assert.Equal(t, stringList(), got.Nameservers)
	})
}

func TestDomainResourceCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mockSvc := new(mocks.DomainService)
	mockSvc.On("Create", ctx, dnsSDK.DomainCreateRequest{DomainName: "backend.acme.corp", VpcID: "vpc-1"}).
		Return(&dnsSDK.DomainOperationResponse{DomainID: "domain-1", DomainName: "backend.acme.corp", VpcID: "vpc-1", Status: dnsSDK.OperationStatusPending}, nil)
	mockSvc.On("Get", ctx, "domain-1").Return(readyDomain(), nil)

	r, s := newTestDomainResource(t, mockSvc)

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, domainPlan()).HasError())

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Create returned errors: %v", resp.Diagnostics)

	var state domainResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, domainState(), state)
	mockSvc.AssertExpectations(t)
}

func TestDomainResourceCreateFailedKeepsTheState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	failed := readyDomain()
	failed.Status = dnsSDK.OperationStatusFailed
	failed.Nameservers = []string{}

	mockSvc := new(mocks.DomainService)
	mockSvc.On("Create", ctx, dnsSDK.DomainCreateRequest{DomainName: "backend.acme.corp", VpcID: "vpc-1"}).
		Return(&dnsSDK.DomainOperationResponse{DomainID: "domain-1", Status: dnsSDK.OperationStatusPending}, nil)
	mockSvc.On("Get", ctx, "domain-1").Return(failed, nil)

	r, s := newTestDomainResource(t, mockSvc)

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, domainPlan()).HasError())

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)

	require.True(t, resp.Diagnostics.HasError())
	var state domainResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, "domain-1", state.ID.ValueString(), "the state has to survive a failed wait, so the domain is tainted and not orphaned")
	assert.Equal(t, "FAILED", state.Status.ValueString())
	mockSvc.AssertExpectations(t)
}

func TestDomainResourceCreateError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mockSvc := new(mocks.DomainService)
	mockSvc.On("Create", ctx, dnsSDK.DomainCreateRequest{DomainName: "backend.acme.corp", VpcID: "vpc-1"}).
		Return(nil, httpError(http.StatusConflict))

	r, s := newTestDomainResource(t, mockSvc)

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, domainPlan()).HasError())

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)

	assert.True(t, resp.Diagnostics.HasError())
	assert.True(t, resp.State.Raw.IsNull(), "nothing was created")
	mockSvc.AssertExpectations(t)
}

func TestDomainResourceRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mockSvc := new(mocks.DomainService)
	mockSvc.On("Get", ctx, "domain-1").Return(readyDomain(), nil)

	r, s := newTestDomainResource(t, mockSvc)

	prior := domainState()
	prior.Status = types.StringValue("PENDING")
	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, prior).HasError())

	resp := &resource.ReadResponse{State: priorState}
	r.Read(ctx, resource.ReadRequest{State: priorState}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Read returned errors: %v", resp.Diagnostics)

	var state domainResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, domainState(), state)
	mockSvc.AssertExpectations(t)
}

func TestDomainResourceReadNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mockSvc := new(mocks.DomainService)
	mockSvc.On("Get", ctx, "domain-1").Return(nil, httpError(http.StatusNotFound))

	r, s := newTestDomainResource(t, mockSvc)

	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, domainState()).HasError())

	resp := &resource.ReadResponse{State: priorState}
	r.Read(ctx, resource.ReadRequest{State: priorState}, resp)

	assert.False(t, resp.Diagnostics.HasError(), "a missing domain is not an error: %v", resp.Diagnostics)
	assert.Equal(t, 1, resp.Diagnostics.WarningsCount())
	assert.True(t, resp.State.Raw.IsNull(), "the domain must leave the state so it gets recreated")
	mockSvc.AssertExpectations(t)
}

func TestDomainResourceReadError(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mockSvc := new(mocks.DomainService)
	mockSvc.On("Get", ctx, "domain-1").Return(nil, httpError(http.StatusForbidden))

	r, s := newTestDomainResource(t, mockSvc)

	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, domainState()).HasError())

	resp := &resource.ReadResponse{State: priorState}
	r.Read(ctx, resource.ReadRequest{State: priorState}, resp)

	assert.True(t, resp.Diagnostics.HasError())
	mockSvc.AssertExpectations(t)
}

func TestDomainResourceDelete(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name      string
		deleteErr error
		wantErr   bool
	}{
		{name: "deleted and gone", deleteErr: nil},
		{name: "already gone", deleteErr: httpError(http.StatusNotFound)},
		{name: "real failure", deleteErr: httpError(http.StatusForbidden), wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			mockSvc := new(mocks.DomainService)
			mockSvc.On("Delete", ctx, "domain-1").Return(tt.deleteErr)
			if tt.deleteErr == nil {
				mockSvc.On("Get", ctx, "domain-1").Return(nil, httpError(http.StatusNotFound))
			}

			r, s := newTestDomainResource(t, mockSvc)

			priorState := tfsdk.State{Schema: s}
			require.False(t, priorState.Set(ctx, domainState()).HasError())

			resp := &resource.DeleteResponse{State: priorState}
			r.Delete(ctx, resource.DeleteRequest{State: priorState}, resp)

			assert.Equal(t, tt.wantErr, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			mockSvc.AssertExpectations(t)
		})
	}
}

func TestDomainResourceImportState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	r, s := newTestDomainResource(t, nil)

	resp := &resource.ImportStateResponse{State: emptyState(ctx, s)}
	r.ImportState(ctx, resource.ImportStateRequest{ID: "domain-1"}, resp)
	require.False(t, resp.Diagnostics.HasError(), "ImportState returned errors: %v", resp.Diagnostics)

	var id types.String
	resp.State.GetAttribute(ctx, path.Root("id"), &id)
	assert.Equal(t, "domain-1", id.ValueString())
}
