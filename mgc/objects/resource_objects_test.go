package objects

import (
	"context"
	"errors"
	"testing"
	"time"

	objSdk "github.com/MagaluCloud/mgc-sdk-go/objectstorage"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/mocks"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/testutils"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

const retainUntil = "2030-12-31T23:59:59Z"

// plannedObject is what Terraform plans for an object whose configuration sets
// only the bucket, the key and the content.
func plannedObject() ObjectStorageObject {
	return ObjectStorageObject{
		Bucket:                    types.StringValue("bucket"),
		Key:                       types.StringValue("key.txt"),
		Content:                   types.StringValue("hello world"),
		ContentType:               types.StringUnknown(),
		ETag:                      types.StringUnknown(),
		Size:                      types.Int64Unknown(),
		LastModified:              types.StringUnknown(),
		ObjectLockRetainUntilDate: types.StringUnknown(),
	}
}

func objectsMock(t *testing.T) *mocks.ObjectService {
	svc := mocks.NewObjectService(t)
	svc.On("UploadStream", mock.Anything, "bucket", "key.txt", mock.Anything, int64(11), "text/plain; charset=utf-8").Return(nil)
	svc.On("Metadata", mock.Anything, "bucket", "key.txt", mock.Anything).
		Return(&objSdk.Object{ETag: `"etag"`, Size: 5, ContentType: "text/plain; charset=utf-8"}, nil)
	return svc
}

func lockedUntil(t *testing.T, date string) *objSdk.ObjectLockInfo {
	until, err := time.Parse(time.RFC3339, date)
	require.NoError(t, err)
	return &objSdk.ObjectLockInfo{Locked: true, RetainUntilDate: &until}
}

func TestObjectStorageObjects_RetainUntilDateOmitted(t *testing.T) {
	tests := []struct {
		name     string
		lockInfo *objSdk.ObjectLockInfo
		lockErr  error
		expected types.String
	}{
		{"no lock", &objSdk.ObjectLockInfo{}, nil, types.StringNull()},
		{"bucket without object lock", nil, errors.New("ObjectLockConfigurationNotFoundError"), types.StringNull()},
		{"locked by the default of the bucket", lockedUntil(t, retainUntil), nil, types.StringValue(retainUntil)},
	}

	for _, tt := range tests {
		t.Run("create, "+tt.name, func(t *testing.T) {
			ctx := context.Background()
			svc := objectsMock(t)
			svc.On("GetObjectLockInfo", mock.Anything, "bucket", "key.txt").Return(tt.lockInfo, tt.lockErr)
			r := &objectStorageObjects{objects: svc}
			sch := testutils.GetResourceTestSchema(t, r).Schema

			plan := tfsdk.Plan{Schema: sch}
			require.False(t, plan.Set(ctx, plannedObject()).HasError())
			resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch}}
			r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)
			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)

			assert.True(t, resp.State.Raw.IsFullyKnown())
			var got ObjectStorageObject
			require.False(t, resp.State.Get(ctx, &got).HasError())
			assert.Equal(t, tt.expected, got.ObjectLockRetainUntilDate)
		})

		// The mock fails the test if the update calls LockObject or UnlockObject.
		t.Run("update, "+tt.name, func(t *testing.T) {
			ctx := context.Background()
			svc := objectsMock(t)
			svc.On("GetObjectLockInfo", mock.Anything, "bucket", "key.txt").Return(tt.lockInfo, tt.lockErr)
			r := &objectStorageObjects{objects: svc}
			sch := testutils.GetResourceTestSchema(t, r).Schema

			old := plannedObject()
			old.Content = types.StringValue("hello")
			old.ContentType = types.StringValue("text/plain; charset=utf-8")
			old.ETag = types.StringValue("old")
			old.Size = types.Int64Value(5)
			old.LastModified = types.StringValue("2026-01-01T00:00:00Z")
			old.ObjectLockRetainUntilDate = tt.expected
			state := tfsdk.State{Schema: sch}
			require.False(t, state.Set(ctx, old).HasError())
			plan := tfsdk.Plan{Schema: sch}
			require.False(t, plan.Set(ctx, plannedObject()).HasError())

			resp := &resource.UpdateResponse{State: tfsdk.State{Schema: sch}}
			r.Update(ctx, resource.UpdateRequest{Plan: plan, State: state}, resp)
			require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)

			assert.True(t, resp.State.Raw.IsFullyKnown())
			var got ObjectStorageObject
			require.False(t, resp.State.Get(ctx, &got).HasError())
			assert.Equal(t, tt.expected, got.ObjectLockRetainUntilDate)
		})
	}
}

func TestObjectStorageObjects_Create_LocksUntilTheConfiguredDate(t *testing.T) {
	ctx := context.Background()
	svc := objectsMock(t)
	svc.On("LockObject", mock.Anything, "bucket", "key.txt", *lockedUntil(t, retainUntil).RetainUntilDate).Return(nil)
	r := &objectStorageObjects{objects: svc}
	sch := testutils.GetResourceTestSchema(t, r).Schema

	planned := plannedObject()
	planned.ObjectLockRetainUntilDate = types.StringValue(retainUntil)
	plan := tfsdk.Plan{Schema: sch}
	require.False(t, plan.Set(ctx, planned).HasError())
	resp := &resource.CreateResponse{State: tfsdk.State{Schema: sch}}
	r.Create(ctx, resource.CreateRequest{Plan: plan}, resp)
	require.False(t, resp.Diagnostics.HasError(), resp.Diagnostics)

	var got ObjectStorageObject
	require.False(t, resp.State.Get(ctx, &got).HasError())
	assert.Equal(t, types.StringValue(retainUntil), got.ObjectLockRetainUntilDate)
}
