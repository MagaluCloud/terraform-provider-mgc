package database

import (
	"context"
	"fmt"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	dbSDK "github.com/MagaluCloud/mgc-sdk-go/dbaas"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/utils"
	"github.com/hashicorp/terraform-plugin-framework-validators/int64validator"
	"github.com/hashicorp/terraform-plugin-framework-validators/stringvalidator"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/boolplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/planmodifier"
	"github.com/hashicorp/terraform-plugin-framework/resource/schema/stringplanmodifier"
	"github.com/hashicorp/terraform-plugin-framework/schema/validator"
	"github.com/hashicorp/terraform-plugin-framework/types"
)

const (
	instanceStatusTimeout      = 90 * time.Minute
	dbaasInstanceProductFamily = "SINGLE_INSTANCE"
	instanceStatusPollInterval = 10 * time.Second
)

type DBaaSInstanceStatus string

const (
	DBaaSInstanceStatusCreating      DBaaSInstanceStatus = "CREATING"
	DBaaSInstanceStatusError         DBaaSInstanceStatus = "ERROR"
	DBaaSInstanceStatusStopped       DBaaSInstanceStatus = "STOPPED"
	DBaaSInstanceStatusReboot        DBaaSInstanceStatus = "REBOOT"
	DBaaSInstanceStatusPending       DBaaSInstanceStatus = "PENDING"
	DBaaSInstanceStatusResizing      DBaaSInstanceStatus = "RESIZING"
	DBaaSInstanceStatusDeleted       DBaaSInstanceStatus = "DELETED"
	DBaaSInstanceStatusActive        DBaaSInstanceStatus = "ACTIVE"
	DBaaSInstanceStatusStarting      DBaaSInstanceStatus = "STARTING"
	DBaaSInstanceStatusStopping      DBaaSInstanceStatus = "STOPPING"
	DBaaSInstanceStatusBackingUp     DBaaSInstanceStatus = "BACKING_UP"
	DBaaSInstanceStatusDeleting      DBaaSInstanceStatus = "DELETING"
	DBaaSInstanceStatusRestoring     DBaaSInstanceStatus = "RESTORING"
	DBaaSInstanceStatusErrorDeleting DBaaSInstanceStatus = "ERROR_DELETING"
	DBaaSInstanceStatusMaintenance   DBaaSInstanceStatus = "MAINTENANCE"
)

func (s DBaaSInstanceStatus) String() string {
	return string(s)
}

func (s DBaaSInstanceStatus) IsActive() bool {
	return string(s) == "ACTIVE"
}

func (s DBaaSInstanceStatus) IsErrorDeleting() bool {
	return string(s) == "ERROR_DELETING"
}

func (s DBaaSInstanceStatus) IsAnyError() bool {
	return strings.Contains(string(s), "ERROR")
}

type DBaaSInstanceModel struct {
	ID                  types.String `tfsdk:"id"`
	Name                types.String `tfsdk:"name"`
	User                types.String `tfsdk:"user"`
	Password            types.String `tfsdk:"password"`
	EngineName          types.String `tfsdk:"engine_name"`
	EngineVersion       types.String `tfsdk:"engine_version"`
	InstanceType        types.String `tfsdk:"instance_type"`
	VolumeSize          types.Int64  `tfsdk:"volume_size"`
	VolumeType          types.String `tfsdk:"volume_type"`
	BackupRetentionDays types.Int64  `tfsdk:"backup_retention_days"`
	BackupStartAt       types.String `tfsdk:"backup_start_at"`
	AvailabilityZone    types.String `tfsdk:"availability_zone"`
	ParameterGroup      types.String `tfsdk:"parameter_group"`
	Status              types.String `tfsdk:"status"`
	InstanceTypeId      types.String `tfsdk:"instance_type_id"`
	EngineID            types.String `tfsdk:"engine_id"`
	SnapshotID          types.String `tfsdk:"snapshot_id"`
	SnapshotSourceID    types.String `tfsdk:"snapshot_source_id"`
	DeletionProtected   types.Bool   `tfsdk:"deletion_protected"`
}

type DBaaSInstanceResource struct {
	dbaasInstances     dbSDK.InstanceService
	dbaasEngines       dbSDK.EngineService
	dbaasInstanceTypes dbSDK.InstanceTypeService
}

func NewDBaaSInstanceResource() resource.Resource {
	return &DBaaSInstanceResource{}
}

func (r *DBaaSInstanceResource) Metadata(_ context.Context, req resource.MetadataRequest, resp *resource.MetadataResponse) {
	resp.TypeName = req.ProviderTypeName + "_dbaas_instances"
}

func (r *DBaaSInstanceResource) Configure(ctx context.Context, req resource.ConfigureRequest, resp *resource.ConfigureResponse) {
	if req.ProviderData == nil {
		return
	}
	dataConfig, ok := req.ProviderData.(utils.DataConfig)
	if !ok {
		resp.Diagnostics.AddError("Failed to get provider data", "Failed to get provider data")
		return
	}

	r.dbaasInstances = dbSDK.New(dataConfig.CoreFor(utils.ServiceDatabase)).Instances()
	r.dbaasEngines = dbSDK.New(dataConfig.CoreFor(utils.ServiceDatabase)).Engines()
	r.dbaasInstanceTypes = dbSDK.New(dataConfig.CoreFor(utils.ServiceDatabase)).InstanceTypes()
}

func (r *DBaaSInstanceResource) Schema(_ context.Context, _ resource.SchemaRequest, resp *resource.SchemaResponse) {
	resp.Schema = schema.Schema{
		Description: "Manages a DBaaS (Database-as-a-Service) instance",
		MarkdownDescription: "To manage a DBaaS instance you should set `engine_name` to `mysql` or `postgresql` " +
			"and the version in `engine_version`. `instance_type` expects the instance type name " +
			"(e.g. `DP2-8-40`), not its ID.",
		Attributes: map[string]schema.Attribute{
			"id": schema.StringAttribute{
				Description: "Unique identifier for the DBaaS instance. Generated automatically on creation.",
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"name": schema.StringAttribute{
				Description: "Name of the DBaaS instance. Must be unique within your account. Cannot be changed after creation.",
				Required:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					stringvalidator.LengthAtMost(100),
				},
			},
			"user": schema.StringAttribute{
				Description: "Master username for the database. Must start with a letter and contain only alphanumeric characters. Required when creating a new instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					stringvalidator.LengthAtMost(25),
					stringvalidator.RegexMatches(
						regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9]*$`),
						"must start with a letter and contain only alphanumeric characters",
					),
				},
				WriteOnly: true,
				Optional:  true,
			},
			"password": schema.StringAttribute{
				Description: "Master password for the database. Must be at least 8 characters long and contain letters, numbers and special characters. Required when creating a new instance.",
				Sensitive:   true,
				WriteOnly:   true,
				Optional:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(8),
					stringvalidator.LengthAtMost(50),
				},
			},
			"engine_name": schema.StringAttribute{
				Description: "Type of database engine to use (e.g., 'mysql', 'postgresql'). Cannot be changed after creation. Required when creating a new instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				Optional: true,
				Computed: true,
			},
			"engine_version": schema.StringAttribute{
				Description: "Version of the database engine (e.g., '8.0', '13.3'). Must be compatible with the selected engine_name. Required when creating a new instance.",
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				Optional: true,
				Computed: true,
			},
			"engine_id": schema.StringAttribute{
				Description: "Unique identifier for the database engine.",
				Computed:    true,
			},
			"instance_type": schema.StringAttribute{
				Description: "Compute and memory capacity of the instance determined by the instance-type field label (e.g., 'DP2-16-40'). Can be changed to scale the instance.",
				Required:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
			},
			"instance_type_id": schema.StringAttribute{
				Description: "Unique identifier for the instance.",
				Computed:    true,
			},
			"volume_size": schema.Int64Attribute{
				Description: "Size of the storage volume in GB. Can be increased but not decreased after creation.",
				Required:    true,
				Validators: []validator.Int64{
					int64validator.Between(10, 50000),
				},
			},
			"volume_type": schema.StringAttribute{
				Description: "Type of the storage volume (e.g., 'CLOUD_NVME15K' or 'CLOUD_NVME20K'). Cannot be changed after creation.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"backup_retention_days": schema.Int64Attribute{
				Description: "Number of days to retain automated backups (1-35 days). Default is 7 days.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.Int64{
					int64validator.Between(1, 35),
				},
			},
			"backup_start_at": schema.StringAttribute{
				Description: "Time to initiate the daily backup in UTC (format: 'HH:MM:SS'). Default is 04:00:00.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
					stringvalidator.RegexMatches(
						regexp.MustCompile(`^([0-1][0-9]|2[0-3]):[0-5][0-9]:[0-5][0-9]$`),
						"must be in format HH:MM:SS (24-hour)",
					),
				},
			},
			"parameter_group": schema.StringAttribute{
				Description: "ID of the parameter group to use for the instance. Not used when restoring from a snapshot.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"availability_zone": schema.StringAttribute{
				Description: "Availability zone to use for the instance. Not used when restoring from a snapshot.",
				Optional:    true,
				Computed:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
					stringplanmodifier.UseStateForUnknown(),
				},
			},
			"status": schema.StringAttribute{
				Description: "Status of the instance.",
				Computed:    true,
			},
			"snapshot_id": schema.StringAttribute{
				Description: "ID of the snapshot to use for the instance. Not used when creating a new instance.",
				Optional:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"snapshot_source_id": schema.StringAttribute{
				Description: "ID of the instance to use for the snapshot. Not used when creating a new instance.",
				Optional:    true,
				Validators: []validator.String{
					stringvalidator.LengthAtLeast(1),
				},
				PlanModifiers: []planmodifier.String{
					stringplanmodifier.RequiresReplace(),
				},
			},
			"deletion_protected": schema.BoolAttribute{
				Description: "Deletion protected.",
				Optional:    true,
				Computed:    true,
				PlanModifiers: []planmodifier.Bool{
					boolplanmodifier.UseStateForUnknown(),
				},
			},
		},
	}
}

func (r *DBaaSInstanceResource) Create(ctx context.Context, req resource.CreateRequest, resp *resource.CreateResponse) {
	var data DBaaSInstanceModel
	resp.Diagnostics.Append(req.Config.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	if data.SnapshotID.ValueString() != "" {
		if data.SnapshotSourceID.IsUnknown() {
			resp.Diagnostics.AddError("Invalid ID", "For restoring a snapshot the snapshot source ID must be known")
			return
		}
		getInstance, err := r.dbaasInstances.Get(ctx, data.SnapshotSourceID.ValueString(), dbSDK.GetInstanceOptions{})
		if err != nil {
			resp.Diagnostics.AddError("Failed to get instance", err.Error())
			return
		}

		var instanceTypeID string
		if data.InstanceType.ValueString() != "" {
			instanceTypeID, err = ValidateAndGetInstanceTypeID(ctx, r.dbaasInstanceTypes.ListAll,
				data.InstanceType.ValueString(), getInstance.EngineID, dbaasInstanceProductFamily)
			if err != nil {
				resp.Diagnostics.AddError("Invalid instance type", err.Error())
				return
			}
		}

		engineDetails, err := r.dbaasEngines.Get(ctx, getInstance.EngineID)
		if err != nil {
			resp.Diagnostics.AddError("Failed to get engine details", err.Error())
			return
		}

		req := dbSDK.RestoreSnapshotRequest{
			Name:                data.Name.ValueString(),
			InstanceTypeID:      instanceTypeID,
			BackupRetentionDays: utils.ConvertInt64PointerToIntPointer(data.BackupRetentionDays.ValueInt64Pointer()),
			BackupStartAt:       data.BackupStartAt.ValueStringPointer(),
			Volume: &dbSDK.InstanceVolumeRequest{
				Size: *utils.ConvertInt64PointerToIntPointer(data.VolumeSize.ValueInt64Pointer()),
				Type: data.VolumeType.ValueString(),
			},
		}
		createdInstance, err := r.dbaasInstances.RestoreSnapshot(ctx, data.SnapshotSourceID.ValueString(), data.SnapshotID.ValueString(), req)
		if err != nil {
			resp.Diagnostics.AddError("Failed to restore snapshot", err.Error())
			return
		}

		data.ID = types.StringValue(createdInstance.ID)
		data.InstanceTypeId = types.StringValue(instanceTypeID)
		data.EngineID = types.StringValue(getInstance.EngineID)
		data.EngineName = types.StringValue(engineDetails.Name)
		data.EngineVersion = types.StringValue(engineDetails.Version)
		data.Password = types.StringNull()
		data.User = types.StringNull()

		result, err := r.waitUntilInstanceStatusMatches(ctx, data.ID.ValueString(), DBaaSInstanceStatusActive.String())
		if err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}
		data.Status = types.StringValue(string(result.Status))
		resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
		return
	}

	engineID, err := ValidateAndGetEngineID(ctx, r.dbaasEngines.ListAll, data.EngineName.ValueString(), data.EngineVersion.ValueString())
	if err != nil {
		resp.Diagnostics.AddError("Invalid engine name", err.Error())
		return
	}

	instanceTypeID, err := ValidateAndGetInstanceTypeID(ctx, r.dbaasInstanceTypes.ListAll, data.InstanceType.ValueString(), engineID, dbaasInstanceProductFamily)
	if err != nil {
		resp.Diagnostics.AddError("Invalid instance type", err.Error())
		return
	}

	params := dbSDK.InstanceCreateRequest{
		Name:           data.Name.ValueString(),
		User:           data.User.ValueString(),
		Password:       data.Password.ValueString(),
		EngineID:       &engineID,
		InstanceTypeID: &instanceTypeID,
		Volume: dbSDK.InstanceVolumeRequest{
			Size: *utils.ConvertInt64PointerToIntPointer(data.VolumeSize.ValueInt64Pointer()),
			Type: data.VolumeType.ValueString(),
		},
		BackupRetentionDays: utils.ConvertInt64PointerToIntPointer(data.BackupRetentionDays.ValueInt64Pointer()),
		BackupStartAt:       data.BackupStartAt.ValueStringPointer(),
		AvailabilityZone:    data.AvailabilityZone.ValueStringPointer(),
		ParameterGroupID:    data.ParameterGroup.ValueStringPointer(),
		DeletionProtected:   data.DeletionProtected.ValueBoolPointer(),
	}

	if !data.DeletionProtected.IsNull() && !data.DeletionProtected.IsUnknown() {
		params.DeletionProtected = data.DeletionProtected.ValueBoolPointer()
	}

	created, err := r.dbaasInstances.Create(ctx, params)
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	data.EngineID = types.StringValue(engineID)
	data.InstanceTypeId = types.StringValue(instanceTypeID)
	data.ID = types.StringValue(created.ID)
	data.Password = types.StringNull()
	data.User = types.StringNull()
	result, err := r.waitUntilInstanceStatusMatches(ctx, data.ID.ValueString(), DBaaSInstanceStatusActive.String())
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}
	data.Status = types.StringValue(string(result.Status))
	data.DeletionProtected = types.BoolValue(result.DeletionProtected)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *DBaaSInstanceResource) Read(ctx context.Context, req resource.ReadRequest, resp *resource.ReadResponse) {
	var data DBaaSInstanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	instance, err := r.dbaasInstances.Get(ctx, data.ID.ValueString(), dbSDK.GetInstanceOptions{})
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	engineName, engineVersion, err := GetEngineNameAndVersionByID(ctx, r.dbaasEngines.Get, instance.EngineID)
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	instanceTypeName, err := GetInstanceTypeNameByID(ctx, r.dbaasInstanceTypes.Get, instance.InstanceTypeID)
	if err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}

	data.InstanceTypeId = types.StringValue(instance.InstanceTypeID)
	data.EngineID = types.StringValue(instance.EngineID)
	data.Name = types.StringValue(instance.Name)
	data.EngineName = types.StringValue(engineName)
	data.EngineVersion = types.StringValue(engineVersion)
	data.InstanceType = types.StringValue(instanceTypeName)
	data.VolumeSize = types.Int64Value(int64(instance.Volume.Size))
	data.VolumeType = types.StringValue(instance.Volume.Type)
	data.BackupRetentionDays = types.Int64Value(int64(instance.BackupRetentionDays))
	data.BackupStartAt = types.StringValue(instance.BackupStartAt)
	data.AvailabilityZone = types.StringValue(instance.AvailabilityZone)
	data.ParameterGroup = types.StringValue(instance.ParameterGroupID)
	data.Status = types.StringValue(string(instance.Status))
	data.Password = types.StringNull()
	data.User = types.StringNull()
	data.DeletionProtected = types.BoolValue(instance.DeletionProtected)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *DBaaSInstanceResource) Update(ctx context.Context, req resource.UpdateRequest, resp *resource.UpdateResponse) {
	var planData DBaaSInstanceModel
	resp.Diagnostics.Append(req.Plan.Get(ctx, &planData)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var stateData DBaaSInstanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &stateData)...)
	if resp.Diagnostics.HasError() {
		return
	}

	var hasResizeUpdate bool
	var instanceResizeRequest dbSDK.InstanceResizeRequest

	if planData.InstanceType.ValueString() != stateData.InstanceType.ValueString() {
		instanceTypeID, err := ValidateAndGetInstanceTypeID(
			ctx, r.dbaasInstanceTypes.ListAll, planData.InstanceType.ValueString(), stateData.EngineID.ValueString(), dbaasInstanceProductFamily,
		)
		if err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}
		stateData.InstanceTypeId = types.StringValue(instanceTypeID)
		stateData.InstanceType = planData.InstanceType
		instanceResizeRequest.InstanceTypeID = &instanceTypeID
		hasResizeUpdate = true
	}

	if planData.VolumeSize.ValueInt64() != stateData.VolumeSize.ValueInt64() {
		instanceResizeRequest.Volume = &dbSDK.InstanceVolumeResizeRequest{
			Size: *utils.ConvertInt64PointerToIntPointer(planData.VolumeSize.ValueInt64Pointer()),
		}
		stateData.VolumeSize = planData.VolumeSize
		hasResizeUpdate = true
	}

	if hasResizeUpdate {
		_, err := r.dbaasInstances.Resize(ctx, stateData.ID.ValueString(), instanceResizeRequest)
		if err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}

		if _, err := r.waitUntilInstanceStatusMatches(ctx, planData.ID.ValueString(), DBaaSInstanceStatusActive.String()); err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}
	}

	deletionProtectedIsDiff := planData.DeletionProtected.ValueBool() != stateData.DeletionProtected.ValueBool()

	if planData.BackupRetentionDays.ValueInt64() != stateData.BackupRetentionDays.ValueInt64() ||
		planData.BackupStartAt.ValueString() != stateData.BackupStartAt.ValueString() ||
		planData.ParameterGroup.ValueString() != stateData.ParameterGroup.ValueString() ||
		deletionProtectedIsDiff {
		stateData.BackupRetentionDays = planData.BackupRetentionDays
		stateData.BackupStartAt = planData.BackupStartAt
		stateData.ParameterGroup = planData.ParameterGroup
		stateData.DeletionProtected = planData.DeletionProtected

		reqParams := dbSDK.DatabaseInstanceUpdateRequest{
			BackupRetentionDays: utils.ConvertInt64PointerToIntPointer(planData.BackupRetentionDays.ValueInt64Pointer()),
			BackupStartAt:       planData.BackupStartAt.ValueStringPointer(),
			ParameterGroupID:    planData.ParameterGroup.ValueStringPointer(),
		}

		if !planData.DeletionProtected.IsNull() && !planData.DeletionProtected.IsUnknown() {
			reqParams.DeletionProtected = planData.DeletionProtected.ValueBoolPointer()
		}

		_, err := r.dbaasInstances.Update(ctx, planData.ID.ValueString(), reqParams)
		if err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}

		if _, err := r.waitUntilInstanceStatusMatches(ctx, planData.ID.ValueString(), DBaaSInstanceStatusActive.String()); err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}
	}

	resp.Diagnostics.Append(resp.State.Set(ctx, &stateData)...)
}

func (r *DBaaSInstanceResource) Delete(ctx context.Context, req resource.DeleteRequest, resp *resource.DeleteResponse) {
	var data DBaaSInstanceModel
	resp.Diagnostics.Append(req.State.Get(ctx, &data)...)
	if resp.Diagnostics.HasError() {
		return
	}

	instanceID := data.ID.ValueString()
	instance, err := r.dbaasInstances.Get(ctx, instanceID, dbSDK.GetInstanceOptions{})

	if err != nil && strings.Contains(err.Error(), strconv.Itoa(http.StatusNotFound)) {
		return
	}
	if DBaaSInstanceStatus(instance.Status) != DBaaSInstanceStatusDeleting {
		err := r.dbaasInstances.Delete(ctx, string(instanceID))
		if err != nil {
			resp.Diagnostics.AddError(utils.ParseSDKError(err))
			return
		}
	}

	if _, err := r.waitUntilInstanceIsDeleted(ctx, instanceID); err != nil {
		resp.Diagnostics.AddError(utils.ParseSDKError(err))
		return
	}
}

func (r *DBaaSInstanceResource) ImportState(ctx context.Context, req resource.ImportStateRequest, resp *resource.ImportStateResponse) {
	data := DBaaSInstanceModel{}
	data.ID = types.StringValue(req.ID)
	resp.Diagnostics.Append(resp.State.Set(ctx, &data)...)
}

func (r *DBaaSInstanceResource) waitUntilInstanceStatusMatches(ctx context.Context, instanceID string, status string) (*dbSDK.InstanceDetail, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, instanceStatusTimeout)
	defer cancel()
	for {
		select {
		case <-timeoutCtx.Done():
			return nil, fmt.Errorf("timeout waiting for instance %s to reach status %s", instanceID, status)
		case <-time.After(instanceStatusPollInterval):
			instance, err := r.dbaasInstances.Get(ctx, instanceID, dbSDK.GetInstanceOptions{})
			if err != nil {
				return nil, err
			}
			currentStatus := DBaaSInstanceStatus(instance.Status)
			if currentStatus.String() == status {
				return instance, nil
			}
			if currentStatus.IsAnyError() {
				return nil, fmt.Errorf("instance %s is in error state", instanceID)
			}
		}
	}
}

func (r *DBaaSInstanceResource) waitUntilInstanceIsDeleted(ctx context.Context, instanceID string) (*dbSDK.InstanceDetail, error) {
	timeoutCtx, cancel := context.WithTimeout(ctx, instanceStatusTimeout)
	defer cancel()
	for {
		select {
		case <-timeoutCtx.Done():
			return nil, fmt.Errorf("timeout waiting for instance %s to be deleted", instanceID)
		case <-time.After(instanceStatusPollInterval):
			instance, err := r.dbaasInstances.Get(ctx, instanceID, dbSDK.GetInstanceOptions{})
			if err != nil && strings.Contains(err.Error(), strconv.Itoa(http.StatusNotFound)) {
				return nil, nil
			}
			if err != nil {
				return nil, err
			}
			currentStatus := DBaaSInstanceStatus(instance.Status)
			if currentStatus.IsAnyError() {
				return nil, fmt.Errorf("instance %s is in error status %s", instanceID, string(currentStatus))
			}
		}
	}
}
