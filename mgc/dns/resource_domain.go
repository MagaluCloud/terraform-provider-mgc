package dns

//go:generate go run github.com/vektra/mockery/v2@v2.53.6 --name=DomainService --srcpkg=github.com/MagaluCloud/mgc-sdk-go/dns --output=../internal/mocks --outpkg=mocks

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	dnsSDK "github.com/MagaluCloud/mgc-sdk-go/dns"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/utils"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/attr"
	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

// domainNameRule is the API pattern without the optional trailing dot, which
// the API normalizes and would otherwise show up as a diff, and with the DNS
// limit of 63 characters per label, which the API pattern leaves out.
var domainNameRule = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?(\.[a-z0-9]([-a-z0-9]{0,61}[a-z0-9])?)*$`)

// maxNameLength is the DNS limit for a whole name.
const maxNameLength = 253

type domainResourceModel struct {
	ID          types.String `tfsdk:"id"`
	DomainName  types.String `tfsdk:"domain_name"`
	VpcID       types.String `tfsdk:"vpc_id"`
	Status      types.String `tfsdk:"status"`
	Nameservers types.List   `tfsdk:"nameservers"`
	CreatedAt   types.String `tfsdk:"created_at"`
	UpdatedAt   types.String `tfsdk:"updated_at"`
}

type domainResource struct {
	domains dnsSDK.DomainService
}

func NewDomainResource() resource.Resource {
	return &domainResource{}
}

func (r *domainResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dns_domain"
}

func (r *domainResource) Configure(_ context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}

	dataConfig, ok := req.ProviderData.(utils.DataConfig)
	if !ok {
		resp.Diagnostics.AddError("Failed to get provider data", "Failed to get provider data")
		return
	}

	r.domains = newDNSClient(dataConfig).Domains()
}

func (r *domainResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: experimentalNotice +
			"Private DNS domain of a VPC. Only resources inside the VPC resolve it, and it is never published " +
			"on the internet, so the name does not need to be a registered domain.\n\n" +
			"The API cannot change a domain: a new `domain_name` or `vpc_id` replaces it, and deleting a domain " +
			"also deletes its records.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "ID of the domain.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"domain_name": schema.StringAttribute{
				Description: "Name of the domain, such as `backend.acme.corp`. Lowercase, without the trailing dot. Unique in the VPC.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.RegexMatches(domainNameRule, "must be a lowercase domain name without the trailing dot, with labels of up to 63 characters, such as backend.acme.corp"),
					stringvalidator.LengthAtMost(maxNameLength),
				},
			},
			"vpc_id": schema.StringAttribute{
				Description: "ID of the VPC whose resources resolve the domain.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"status": schema.StringAttribute{
				Description: "Status of the domain: `PENDING`, `READY` or `FAILED`.",
				Computed:    true,
			},
			"nameservers": schema.ListAttribute{
				Description: "Name servers of the domain, assigned once it is `READY`. They answer only inside the VPC.",
				Computed:    true,
				ElementType: types.StringType,
			},
			"created_at": schema.StringAttribute{
				Description: "Creation date of the domain, in RFC 3339.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"updated_at": schema.StringAttribute{
				Description: "Date of the last status change of the domain, in RFC 3339.",
				Computed:    true,
			},
		},
	}
}

func (r *domainResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var plan domainResourceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	created, err := r.domains.Create(ctx, dnsSDK.DomainCreateRequest{
		DomainName: plan.DomainName.ValueString(),
		VpcID:      plan.VpcID.ValueString(),
	})
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	// Saved before the wait: a failed wait then taints the domain instead of orphaning it.
	plan.ID = types.StringValue(created.DomainID)
	plan.Status = types.StringValue(string(created.Status))
	plan.Nameservers = types.ListNull(types.StringType)
	plan.CreatedAt = types.StringNull()
	plan.UpdatedAt = types.StringNull()
	resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var domain *dnsSDK.Domain
	err = waitReady(ctx, pollInterval, operationTimeout, func() (dnsSDK.OperationStatus, error) {
		current, err := r.domains.Get(ctx, created.DomainID)
		if err != nil {
			return "", err
		}
		domain = current
		return current.Status, nil
	})
	if domain != nil {
		plan = flattenDomain(plan, *domain)
		resp.Diagnostics.Append(resp.State.Set(ctx, &plan)...)
	}
	if err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("DNS domain %s did not become READY", created.DomainID), waitErrorDetail(err))
	}
}

func (r *domainResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data domainResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	domain, err := r.domains.Get(ctx, data.ID.ValueString())
	if err != nil {
		if isNotFound(err) {
			resp.Diagnostics.AddWarning(
				"DNS domain not found",
				fmt.Sprintf("Domain %s no longer exists; it was removed from the state and will be recreated.", data.ID.ValueString()),
			)
			resp.State.RemoveResource(ctx)
			return
		}
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	data = flattenDomain(data, *domain)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *domainResource) Update(_ context.Context, _ resource.UpdateRequest, resp *resource.UpdateResponse) {
	resp.Diagnostics.AddError("Update is not supported for the DNS domain", "Every argument of the domain replaces it.")
}

func (r *domainResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data domainResourceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	id := data.ID.ValueString()
	err := r.domains.Delete(ctx, id)
	if isNotFound(err) {
		return
	}
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	err = waitGone(ctx, pollInterval, operationTimeout, func() error {
		_, err := r.domains.Get(ctx, id)
		return err
	})
	if err != nil {
		resp.Diagnostics.AddError(fmt.Sprintf("DNS domain %s was not deleted", id), waitErrorDetail(err))
	}
}

func (r *domainResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	resource.ImportStatePassthroughID(ctx, path.Root("id"), req, resp)
}

func flattenDomain(tfData domainResourceModel, domain dnsSDK.Domain) domainResourceModel {
	tfData.ID = types.StringValue(domain.DomainID)
	tfData.DomainName = types.StringValue(strings.TrimSuffix(domain.DomainName, "."))
	tfData.VpcID = utils.FlattenStringValue(tfData.VpcID, &domain.VpcID)
	tfData.Status = types.StringValue(string(domain.Status))
	tfData.Nameservers = stringsToList(domain.Nameservers)
	tfData.CreatedAt = optionalString(domain.CreatedAt)
	tfData.UpdatedAt = optionalString(domain.UpdatedAt)

	return tfData
}

func stringsToList(values []string) types.List {
	elements := make([]attr.Value, 0, len(values))
	for _, v := range values {
		elements = append(elements, types.StringValue(v))
	}
	return types.ListValueMust(types.StringType, elements)
}
