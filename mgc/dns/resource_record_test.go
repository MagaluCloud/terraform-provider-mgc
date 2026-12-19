package dns

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	dnsSDK "github.com/MagaluCloud/mgc-sdk-go/dns"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/mocks"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/testutils"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func stringSet(values ...string) types.Set {
	elements := make([]attr.Value, 0, len(values))
	for _, v := range values {
		elements = append(elements, types.StringValue(v))
	}
	return types.SetValueMust(types.StringType, elements)
}

func intPtr(v int) *int {
	return &v
}

func newTestRecordResource(t *testing.T, svc dnsSDK.RecordService) (*recordResource, schema.Schema) {
	t.Helper()

	r := &recordResource{records: svc}
	return r, testutils.GetResourceTestSchema(t, r).Schema
}

func readyRecord() *dnsSDK.Record {
	return &dnsSDK.Record{
		RecordID:  "record-1",
		DomainID:  "domain-1",
		Name:      "www",
		FQDN:      "www.backend.acme.corp",
		Type:      dnsSDK.RecordTypeA,
		TTL:       300,
		DNSTarget: []string{"203.0.113.10", "203.0.113.11"},
		Status:    dnsSDK.OperationStatusReady,
		CreatedAt: "2026-08-31T10:00:00Z",
		UpdatedAt: "2026-08-31T10:05:00Z",
	}
}

func recordState() recordResourceModel {
	return recordResourceModel{
		ID:        types.StringValue("record-1"),
		DomainID:  types.StringValue("domain-1"),
		Name:      types.StringValue("www"),
		Type:      types.StringValue("A"),
		TTL:       types.Int64Value(300),
		DNSTarget: stringSet("203.0.113.10", "203.0.113.11"),
		FQDN:      types.StringValue("www.backend.acme.corp"),
		Status:    types.StringValue("READY"),
		CreatedAt: types.StringValue("2026-08-31T10:00:00Z"),
		UpdatedAt: types.StringValue("2026-08-31T10:05:00Z"),
	}
}

func recordPlan() recordResourceModel {
	return recordResourceModel{
		ID:        types.StringUnknown(),
		DomainID:  types.StringValue("domain-1"),
		Name:      types.StringValue("www"),
		Type:      types.StringValue("A"),
		TTL:       types.Int64Value(300),
		DNSTarget: stringSet("203.0.113.10", "203.0.113.11"),
		FQDN:      types.StringUnknown(),
		Status:    types.StringUnknown(),
		CreatedAt: types.StringUnknown(),
		UpdatedAt: types.StringUnknown(),
	}
}

func TestRecordResourceMetadata(t *testing.T) {
	t.Parallel()

	resp := &resource.MetadataResponse{}
	NewRecordResource().Metadata(context.Background(), resource.MetadataRequest{ProviderTypeName: "mgc"}, resp)

	assert.Equal(t, "mgc_dns_record", resp.TypeName)
}

func TestRecordResourceSchema(t *testing.T) {
	t.Parallel()

	_, s := newTestRecordResource(t, nil)

	for _, name := range []string{"domain_id", "name", "type"} {
		attribute := s.Attributes[name].(schema.StringAttribute)
		assert.True(t, attribute.Required, name)
		assert.NotEmpty(t, attribute.PlanModifiers, "the API cannot change %s, so it replaces the record", name)
	}

	ttl := s.Attributes["ttl"].(schema.Int64Attribute)
	assert.True(t, ttl.Optional)
	assert.True(t, ttl.Computed)
	assert.NotNil(t, ttl.Default, "removing ttl from the config goes back to the API default")
	assert.Empty(t, ttl.PlanModifiers, "ttl is updated in place")

	target := s.Attributes["dns_target"].(schema.SetAttribute)
	assert.True(t, target.Required)
	assert.Empty(t, target.PlanModifiers, "dns_target is updated in place")

	for _, name := range []string{"id", "fqdn", "status", "created_at", "updated_at"} {
		assert.True(t, s.Attributes[name].IsComputed(), name)
	}
}

func TestRecordNameValidator(t *testing.T) {
	t.Parallel()

	tests := []struct {
		value string
		valid bool
	}{
		{value: "www", valid: true},
		{value: "api.v2", valid: true},
		{value: "_service", valid: true},
		{value: "*", valid: true},
		{value: "www.", valid: false},
		{value: "WWW", valid: false},
		{value: "@", valid: false},
		{value: label(63), valid: true},
		{value: label(64), valid: false},
		{value: "api." + label(64), valid: false},
		{value: label(63) + "." + label(63) + "." + label(63) + "." + label(62), valid: false},
	}

	_, s := newTestRecordResource(t, nil)

	for _, tt := range tests {
		t.Run(fmt.Sprintf("%.40s (%d chars)", tt.value, len(tt.value)), func(t *testing.T) {
			t.Parallel()
			resp := validateString(s, "name", tt.value)
			assert.Equal(t, !tt.valid, resp.Diagnostics.HasError(), "%s: %v", tt.value, resp.Diagnostics)
		})
	}
}

func TestRecordDomainIDRejectsEmpty(t *testing.T) {
	t.Parallel()

	_, s := newTestRecordResource(t, nil)

	assert.True(t, validateString(s, "domain_id", "").Diagnostics.HasError(), "an empty domain_id has to fail in the plan, not in the apply")
	assert.False(t, validateString(s, "domain_id", "domain-1").Diagnostics.HasError())
}

func TestRecordTargetsMatchTheType(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		recordType types.String
		targets    types.Set
		wantErrors int
	}{
		{name: "A with IPv4", recordType: types.StringValue("A"), targets: stringSet("10.0.0.1", "10.0.0.2")},
		{name: "A with text", recordType: types.StringValue("A"), targets: stringSet("not-an-ip"), wantErrors: 1},
		{name: "A with IPv6", recordType: types.StringValue("A"), targets: stringSet("2001:db8::1"), wantErrors: 1},
		{name: "A with one bad value", recordType: types.StringValue("A"), targets: stringSet("10.0.0.1", "nope"), wantErrors: 1},
		{name: "AAAA with IPv6", recordType: types.StringValue("AAAA"), targets: stringSet("2001:db8::1", "2001:DB8::2")},
		{name: "AAAA with IPv4", recordType: types.StringValue("AAAA"), targets: stringSet("10.0.0.1"), wantErrors: 1},
		{name: "AAAA with a zone", recordType: types.StringValue("AAAA"), targets: stringSet("fe80::1%eth0"), wantErrors: 1},
		{name: "CNAME with a host name", recordType: types.StringValue("CNAME"), targets: stringSet("www.backend.acme.corp")},
		{name: "CNAME with a trailing dot", recordType: types.StringValue("CNAME"), targets: stringSet("target.example.internal.")},
		{name: "CNAME with an invalid host", recordType: types.StringValue("CNAME"), targets: stringSet("bad_host!"), wantErrors: 1},
		{name: "CNAME with a leading hyphen", recordType: types.StringValue("CNAME"), targets: stringSet("-bad.example"), wantErrors: 1},
		{name: "CNAME with a 64 char label", recordType: types.StringValue("CNAME"), targets: stringSet(label(64) + ".example"), wantErrors: 1},
		// How many targets a CNAME takes is the API's call.
		{name: "CNAME with two targets", recordType: types.StringValue("CNAME"), targets: stringSet("a.example", "b.example")},
		{name: "targets not known yet", recordType: types.StringValue("CNAME"), targets: types.SetUnknown(types.StringType)},
		{
			name:       "one target not known yet",
			recordType: types.StringValue("CNAME"),
			targets:    types.SetValueMust(types.StringType, []attr.Value{types.StringUnknown()}),
		},
		{name: "type not known yet", recordType: types.StringUnknown(), targets: stringSet("not-an-ip")},
		{name: "unsupported type is left to its own validator", recordType: types.StringValue("MX"), targets: stringSet("not-an-ip")},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			r, s := newTestRecordResource(t, nil)

			config := recordPlan()
			config.Type = tt.recordType
			config.DNSTarget = tt.targets
			plan := tfsdk.Plan{Schema: s}
			require.False(t, plan.Set(ctx, config).HasError())

			resp := &resource.ValidateConfigResponse{}
			r.ValidateConfig(ctx, resource.ValidateConfigRequest{Config: tfsdk.Config{Schema: s, Raw: plan.Raw}}, resp)

			assert.Equal(t, tt.wantErrors, resp.Diagnostics.ErrorsCount(), "%v", resp.Diagnostics)
		})
	}
}

func TestFlattenRecord(t *testing.T) {
	t.Parallel()

	t.Run("ready record", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, recordState(), flattenRecord(recordPlan(), *readyRecord()))
	})

	t.Run("trailing dot from the api does not change the name", func(t *testing.T) {
		t.Parallel()
		r := readyRecord()
		r.Name = "www."
		assert.Equal(t, "www", flattenRecord(recordPlan(), *r).Name.ValueString())
	})

	t.Run("unknown timestamps are null", func(t *testing.T) {
		t.Parallel()
		r := readyRecord()
		r.CreatedAt = ""
		r.UpdatedAt = ""

		got := flattenRecord(recordPlan(), *r)
		assert.True(t, got.CreatedAt.IsNull())
		assert.True(t, got.UpdatedAt.IsNull())
	})
}

func TestRecordResourceCreate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	mockSvc := new(mocks.RecordService)
	mockSvc.On("Create", ctx, "domain-1", dnsSDK.RecordCreateRequest{
		Name:      "www",
		Type:      dnsSDK.RecordTypeA,
		TTL:       intPtr(300),
		DNSTarget: []string{"203.0.113.10", "203.0.113.11"},
	}).Return(&dnsSDK.RecordOperationResponse{RecordID: "record-1", FQDN: "www.backend.acme.corp", Status: dnsSDK.OperationStatusPending}, nil)
	mockSvc.On("Get", ctx, "domain-1", "record-1").Return(readyRecord(), nil)

	r, s := newTestRecordResource(t, mockSvc)

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, recordPlan()).HasError())

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Create returned errors: %v", resp.Diagnostics)

	var state recordResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, recordState(), state)
	mockSvc.AssertExpectations(t)
}

func TestRecordResourceCreateFailedKeepsTheState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	failed := readyRecord()
	failed.Status = dnsSDK.OperationStatusFailed

	mockSvc := new(mocks.RecordService)
	mockSvc.On("Create", ctx, "domain-1", dnsSDK.RecordCreateRequest{
		Name:      "www",
		Type:      dnsSDK.RecordTypeA,
		TTL:       intPtr(300),
		DNSTarget: []string{"203.0.113.10", "203.0.113.11"},
	}).Return(&dnsSDK.RecordOperationResponse{RecordID: "record-1", Status: dnsSDK.OperationStatusPending}, nil)
	mockSvc.On("Get", ctx, "domain-1", "record-1").Return(failed, nil)

	r, s := newTestRecordResource(t, mockSvc)

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, recordPlan()).HasError())

	resp := &resource.CreateResponse{State: tfsdk.State{Schema: s}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)

	require.True(t, resp.Diagnostics.HasError())
	var state recordResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, "record-1", state.ID.ValueString(), "the state has to survive a failed wait")
	assert.Equal(t, "FAILED", state.Status.ValueString())
	mockSvc.AssertExpectations(t)
}

func TestRecordResourceUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	updated := readyRecord()
	updated.TTL = 600
	updated.DNSTarget = []string{"203.0.113.20"}
	updated.UpdatedAt = "2026-08-31T11:00:00Z"

	mockSvc := new(mocks.RecordService)
	mockSvc.On("Replace", ctx, "domain-1", "record-1", dnsSDK.RecordReplaceRequest{TTL: 600, DNSTarget: []string{"203.0.113.20"}}).
		Return(&dnsSDK.RecordOperationResponse{RecordID: "record-1", Status: dnsSDK.OperationStatusPending}, nil)
	mockSvc.On("Get", ctx, "domain-1", "record-1").Return(updated, nil)

	r, s := newTestRecordResource(t, mockSvc)

	planned := recordState()
	planned.TTL = types.Int64Value(600)
	planned.DNSTarget = stringSet("203.0.113.20")
	planned.Status = types.StringUnknown()
	planned.UpdatedAt = types.StringUnknown()

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, planned).HasError())
	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, recordState()).HasError())

	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s}}
	r.Update(ctx, resource.UpdateRequest{Plan: plan, State: priorState}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Update returned errors: %v", resp.Diagnostics)

	var state recordResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, int64(600), state.TTL.ValueInt64())
	assert.Equal(t, stringSet("203.0.113.20"), state.DNSTarget)
	assert.Equal(t, "READY", state.Status.ValueString())
	assert.Equal(t, "2026-08-31T11:00:00Z", state.UpdatedAt.ValueString())
	mockSvc.AssertExpectations(t)
}

func TestRecordResourceUpdateFailedKeepsTheReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	failed := readyRecord()
	failed.TTL = 600
	failed.Status = dnsSDK.OperationStatusFailed

	mockSvc := new(mocks.RecordService)
	mockSvc.On("Replace", ctx, "domain-1", "record-1", dnsSDK.RecordReplaceRequest{TTL: 600, DNSTarget: []string{"203.0.113.10", "203.0.113.11"}}).
		Return(&dnsSDK.RecordOperationResponse{RecordID: "record-1", Status: dnsSDK.OperationStatusPending}, nil)
	mockSvc.On("Get", ctx, "domain-1", "record-1").Return(failed, nil)

	r, s := newTestRecordResource(t, mockSvc)

	planned := recordState()
	planned.TTL = types.Int64Value(600)
	planned.Status = types.StringUnknown()
	planned.UpdatedAt = types.StringUnknown()

	plan := tfsdk.Plan{Schema: s}
	require.False(t, plan.Set(ctx, planned).HasError())
	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, recordState()).HasError())

	resp := &resource.UpdateResponse{State: tfsdk.State{Schema: s}}
	r.Update(ctx, resource.UpdateRequest{Plan: plan, State: priorState}, resp)

	require.True(t, resp.Diagnostics.HasError())
	var state recordResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, int64(600), state.TTL.ValueInt64(), "the state reflects the replacement the API accepted")
	assert.Equal(t, "FAILED", state.Status.ValueString())
	mockSvc.AssertExpectations(t)
}

func TestRecordResourceReadNotFound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// A record under a deleted domain is also a 404.
	mockSvc := new(mocks.RecordService)
	mockSvc.On("Get", ctx, "domain-1", "record-1").Return(nil, httpError(http.StatusNotFound))

	r, s := newTestRecordResource(t, mockSvc)

	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, recordState()).HasError())

	resp := &resource.ReadResponse{State: priorState}
	r.Read(ctx, resource.ReadRequest{State: priorState}, resp)

	assert.False(t, resp.Diagnostics.HasError(), "a missing record is not an error: %v", resp.Diagnostics)
	assert.Equal(t, 1, resp.Diagnostics.WarningsCount())
	assert.True(t, resp.State.Raw.IsNull())
	mockSvc.AssertExpectations(t)
}

func TestRecordResourceRead(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	current := readyRecord()
	current.TTL = 900

	mockSvc := new(mocks.RecordService)
	mockSvc.On("Get", ctx, "domain-1", "record-1").Return(current, nil)

	r, s := newTestRecordResource(t, mockSvc)

	priorState := tfsdk.State{Schema: s}
	require.False(t, priorState.Set(ctx, recordState()).HasError())

	resp := &resource.ReadResponse{State: priorState}
	r.Read(ctx, resource.ReadRequest{State: priorState}, resp)
	require.False(t, resp.Diagnostics.HasError(), "Read returned errors: %v", resp.Diagnostics)

	var state recordResourceModel
	resp.State.Get(ctx, &state)
	assert.Equal(t, int64(900), state.TTL.ValueInt64(), "a change made out of band shows up in the refresh")
	mockSvc.AssertExpectations(t)
}

func TestRecordResourceDelete(t *testing.T) {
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

			mockSvc := new(mocks.RecordService)
			mockSvc.On("Delete", ctx, "domain-1", "record-1").Return(tt.deleteErr)
			if tt.deleteErr == nil {
				mockSvc.On("Get", ctx, "domain-1", "record-1").Return(nil, httpError(http.StatusNotFound))
			}

			r, s := newTestRecordResource(t, mockSvc)

			priorState := tfsdk.State{Schema: s}
			require.False(t, priorState.Set(ctx, recordState()).HasError())

			resp := &resource.DeleteResponse{State: priorState}
			r.Delete(ctx, resource.DeleteRequest{State: priorState}, resp)

			assert.Equal(t, tt.wantErr, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			mockSvc.AssertExpectations(t)
		})
	}
}

func TestRecordResourceImportState(t *testing.T) {
	t.Parallel()

	tests := []struct {
		id       string
		wantErr  bool
		domainID string
		recordID string
	}{
		{id: "domain-1,record-1", domainID: "domain-1", recordID: "record-1"},
		{id: "record-1", wantErr: true},
		{id: "domain-1,", wantErr: true},
		{id: "a,b,c", wantErr: true},
	}

	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			r, s := newTestRecordResource(t, nil)

			resp := &resource.ImportStateResponse{State: emptyState(ctx, s)}
			r.ImportState(ctx, resource.ImportStateRequest{ID: tt.id}, resp)

			if tt.wantErr {
				assert.True(t, resp.Diagnostics.HasError())
				return
			}
			require.False(t, resp.Diagnostics.HasError(), "ImportState returned errors: %v", resp.Diagnostics)

			var domainID, id types.String
			resp.State.GetAttribute(ctx, path.Root("domain_id"), &domainID)
			resp.State.GetAttribute(ctx, path.Root("id"), &id)
			assert.Equal(t, tt.domainID, domainID.ValueString())
			assert.Equal(t, tt.recordID, id.ValueString())
		})
	}
}
