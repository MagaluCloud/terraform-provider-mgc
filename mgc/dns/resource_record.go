package dns

//go:generate go run github.com/vektra/mockery/v2@v2.53.6 --name=RecordService --srcpkg=github.com/MagaluCloud/mgc-sdk-go/dns --output=../internal/mocks --outpkg=mocks

import (
	"context"
	"fmt"
	"net/netip"
	"regexp"
	"slices"
	"strings"

	dnsSDK "github.com/MagaluCloud/mgc-sdk-go/dns"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/utils"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/setvalidator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/int64default"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const defaultTTL = 300

// recordNameRule is the API pattern without the optional trailing dot and with
// the DNS limit of 63 characters per label.
var recordNameRule = regexp.MustCompile(`^(\*|[a-z0-9_]([-a-z0-9_]{0,61}[a-z0-9_])?)(\.[a-z0-9_]([-a-z0-9_]{0,61}[a-z0-9_])?)*$`)

// hostNameRule accepts any DNS name: the API may store it in another case, and
// underscores show up in real CNAME targets.
var hostNameRule = regexp.MustCompile(`^[A-Za-z0-9_]([-A-Za-z0-9_]{0,61}[A-Za-z0-9_])?(\.[A-Za-z0-9_]([-A-Za-z0-9_]{0,61}[A-Za-z0-9_])?)*\.?$`)

// targetRules returns, for each record type, why a target is invalid, or "".
var targetRules = map[dnsSDK.RecordType]func(target string) string{
	dnsSDK.RecordTypeA: func(target string) string {
		if addr, err := netip.ParseAddr(target); err != nil || !addr.Is4() {
			return "is not an IPv4 address, which an A record requires"
		}
		return ""
	},
	dnsSDK.RecordTypeAAAA: func(target string) string {
		if addr, err := netip.ParseAddr(target); err != nil || !addr.Is6() || addr.Zone() != "" {
			return "is not an IPv6 address, which an AAAA record requires"
		}
		return ""
	},
	dnsSDK.RecordTypeCNAME: func(target string) string {
		if !hostNameRule.MatchString(target) || len(strings.TrimSuffix(target, ".")) > maxNameLength {
			return "is not a host name, which a CNAME record requires"
		}
		return ""
	},
}

var _ resource.ResourceWithValidateConfig = &recordResource{}

type recordResourceModel struct {
	ID        types.String `tfsdk:"id"`
	DomainID  types.String `tfsdk:"domain_id"`
	Name      types.String `tfsdk:"name"`
	Type      types.String `tfsdk:"type"`
	TTL       types.Int64  `tfsdk:"ttl"`
	DNSTarget types.Set    `tfsdk:"dns_target"`
	FQDN      types.String `tfsdk:"fqdn"`
	Status    types.String `tfsdk:"status"`
	CreatedAt types.String `tfsdk:"created_at"`
	UpdatedAt types.String `tfsdk:"updated_at"`
}

type recordResource struct {
	records dnsSDK.RecordService
}

func NewRecordResource() resource.Resource {
	return &recordResource{}
}

func (r *recordResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_record"
}

func (r *recordResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	dataConfig, ok := req.ProviderData.(utils.DataConfig)
	if !ok {
		resp.Diagnostics.AddError("Failed to get provider data", "Failed to get provider data")
		return
	}

	r.records = newDNSClient(dataConfig).Records()
}

func (r *recordResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: experimentalNotice +
			"Record of a private DNS domain (`mgc_dns_domain`). `ttl` and `dns_target` change in place; " +
			"a new `domain_id`, `name` or `type` replaces the record.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the record.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"domain_id": schema.StringAttribute{
				Description: "ID of the domain the record belongs to.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"name": schema.StringAttribute{
				Description: "Name of the record inside the domain, such as `www` or `api.v2`; `*` makes a wildcard record. " +
					"Lowercase, without the trailing dot. The domain apex is not supported.",
				Required: true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(recordNameRule, "must be a lowercase name without the trailing dot, with labels of up to 63 characters, such as www, api.v2 or *"),
					stringvalidator.LengthAtMost(maxNameLength),
				},
			},
			"type": schema.StringAttribute{
				Description: "Type of the record: `A`, `AAAA` or `CNAME`.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.OneOf(string(dnsSDK.RecordTypeA), string(dnsSDK.RecordTypeAAAA), string(dnsSDK.RecordTypeCNAME)),
				},
			},
			"ttl": schema.Int64Attribute{
				Description: fmt.Sprintf("Time to live of the record, in seconds, from 60 to 86400. Defaults to %d.", defaultTTL),
				Optional:    true,
				Computed:    true,
				Default:     int64default.StaticInt64(defaultTTL),
				Validators: []validator.Int64{
					int64validator.Between(60, 86400),
				},
			},
			"dns_target": schema.SetAttribute{
				Description: "Values of the record, 1 to 50: IPv4 addresses for `A`, IPv6 addresses for `AAAA` and a host name for `CNAME`.",
				Required:    true,
				ElementType: types.StringType,
				Validators: []validator.Set{
					setvalidator.SizeBetween(1, 50),
				},
			},
			"fqdn": schema.StringAttribute{
				Description: "Fully qualified name of the record, such as `www.backend.acme.corp`.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"status": schema.StringAttribute{
				Description: "Status of the record: `PENDING`, `READY` or `FAILED`.",
				Computed:    true,
			},
			"created_at": schema.StringAttribute{
				Description: "Creation date of the record, in RFC 3339.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"updated_at": schema.StringAttribute{
				Description: "Date of the last change of the record, in RFC 3339.",
				Computed:    true,
			},
		},
	}
}

// ValidateConfig checks each target against the record type. Values still
// unknown in the plan are left to the API.
func (r *recordResource) ValidateConfig(ctx context.Context, req resource.ValidateConfigRequest, resp *resource.ValidateConfigResponse) {
	var recordType types.String
	var targets types.Set
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("type"), &recordType)...)
	resp.Diagnostics.Append(req.Config.GetAttribute(ctx, path.Root("dns_target"), &targets)...)
	if resp.Diagnostics.HasError() || recordType.IsNull() || recordType.IsUnknown() || targets.IsNull() || targets.IsUnknown() {
		return
	}

	rule, ok := targetRules[dnsSDK.RecordType(recordType.ValueString())]
	if !ok {
		return
	}

	for _, element := range targets.Elements() {
		target, ok := element.(types.String)
		if !ok || target.IsNull() || target.IsUnknown() {
			continue
		}
		if reason := rule(target.ValueString()); reason != "" {
			resp.Diagnostics.AddAttributeError(
				path.Root("dns_target").AtSetValue(target),
				"Invalid DNS target",
				fmt.Sprintf("%q %s.", target.ValueString(), reason),
			)
		}
	}
}

func (r *recordResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan recordResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	domainID := plan.DomainID.ValueString()
	ttl := int(plan.TTL.ValueInt64())
	created, err := r.records.Create(ctx, domainID, dnsSDK.RecordCreateRequest{
		Name:      plan.Name.ValueString(),
		Type:      dnsSDK.RecordType(plan.Type.ValueString()),
		TTL:       &ttl,
		DNSTarget: targets(plan.DNSTarget),
	})
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	// Saved before the wait: a failed wait then taints the record instead of orphaning it.
	plan.ID = types.StringValue(created.RecordID)
	plan.FQDN = optionalString(created.FQDN)
	plan.Status = types.StringValue(string(created.Status))
	plan.CreatedAt = types.StringNull()
	plan.UpdatedAt = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.waitRecord(ctx, &plan); err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("DNS record %s did not become READY", created.RecordID), waitErrorDetail(err))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *recordResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data recordResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	record, err := r.records.Get(ctx, data.DomainID.ValueString(), data.ID.ValueString())
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning(
				"DNS record not found",
				fmt.Sprintf("Record %s no longer exists in domain %s; it was removed from the state and will be recreated.",
					data.ID.ValueString(), data.DomainID.ValueString()),
			)
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	data = flattenRecord(data, *record)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *recordResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var plan, state recordResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	resp.Diagnostics.Append(req.State.Get(ctx, &state)...)
	if resp.Diagnostics.HasError() {
		return
	}

	replaced, err := r.records.Replace(ctx, state.DomainID.ValueString(), state.ID.ValueString(), dnsSDK.RecordReplaceRequest{
		TTL:       int(plan.TTL.ValueInt64()),
		DNSTarget: targets(plan.DNSTarget),
	})
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	// Saved before the wait, so the state holds the replacement the API accepted.
	plan.ID = state.ID
	plan.FQDN = state.FQDN
	plan.CreatedAt = state.CreatedAt
	plan.UpdatedAt = state.UpdatedAt
	plan.Status = types.StringValue(string(replaced.Status))
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if err := r.waitRecord(ctx, &plan); err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("DNS record %s did not become READY", state.ID.ValueString()), waitErrorDetail(err))
	}
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
}

func (r *recordResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data recordResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	domainID, id := data.DomainID.ValueString(), data.ID.ValueString()
	err := r.records.Delete(ctx, domainID, id)
	if isNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	err = waitGone(ctx, pollInterval, operationTimeout, func() error {
		_, err := r.records.Get(ctx, domainID, id)
		return err
	})
	if err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("DNS record %s was not deleted", id), waitErrorDetail(err))
	}
}

func (r *recordResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	parts := strings.Split(req.ID, ",")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		resp.Diagnostics.AddError("Invalid import ID", "Use `<domain_id>,<record_id>`.")
		return
	}

	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("domain_id"), parts[0])...)
	resp.Diagnostics.Append(resp.State.SetAttribute(ctx, path.Root("id"), parts[1])...)
}

// waitRecord waits for the record to be READY and flattens the last read into data,
// so the status a failed wait ends with reaches the state.
func (r *recordResource) waitRecord(ctx context.Context, data *recordResourceModel) error {
	domainID, id := data.DomainID.ValueString(), data.ID.ValueString()

	var record *dnsSDK.Record
	err := waitReady(ctx, pollInterval, operationTimeout, func() (dnsSDK.OperationStatus, error) {
		current, err := r.records.Get(ctx, domainID, id)
		if err != nil {
			return "", err
		}
		record = current
		return current.Status, nil
	})
	if record != nil {
		*data = flattenRecord(*data, *record)
	}
	return err
}

func flattenRecord(tfData recordResourceModel, record dnsSDK.Record) recordResourceModel {
	tfData.ID = types.StringValue(record.RecordID)
	tfData.DomainID = utils.FlattenStringValue(tfData.DomainID, &record.DomainID)
	tfData.Name = types.StringValue(strings.TrimSuffix(record.Name, "."))
	tfData.Type = types.StringValue(string(record.Type))
	tfData.TTL = types.Int64Value(int64(record.TTL))
	tfData.DNSTarget = utils.FlattenTypeSetStringArray(tfData.DNSTarget, &record.DNSTarget)
	tfData.FQDN = optionalString(record.FQDN)
	tfData.Status = types.StringValue(string(record.Status))
	tfData.CreatedAt = optionalString(record.CreatedAt)
	tfData.UpdatedAt = optionalString(record.UpdatedAt)

	return tfData
}

// targets sorts the set so the request does not depend on the set's order.
func targets(set types.Set) []string {
	values := utils.ConvertTypeSetToStringArray(set)
	if values == nil {
		return nil
	}
	sorted := slices.Clone(*values)
	slices.Sort(sorted)
	return sorted
}
