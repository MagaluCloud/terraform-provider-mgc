package blockstorage

import (
	"context"
	"errors"
	"net/http"
	"testing"

	storageSDK "github.com/MagaluCloud/mgc-sdk-go/blockstorage"
	clientSDK "github.com/MagaluCloud/mgc-sdk-go/client"
	"github.com/MagaluCloud/terraform-provider-mgc/mgc/internal/testutils"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
)

type mockVolumeService struct {
	mock.Mock
	storageSDK.VolumeService
}

func (m *mockVolumeService) Get(ctx context.Context, id string, expand []storageSDK.SnapshotExpand) (*storageSDK.Volume, error) {
	args := m.Called(ctx, id, expand)
	res, _ := args.Get(0).(*storageSDK.Volume)
	return res, args.Error(1)
}

func volumeReadState(t *testing.T, r *bsVolumes, id string) tfsdk.State {
	t.Helper()
	schemaResp := testutils.GetResourceTestSchema(t, r)
	state := tfsdk.State{Schema: schemaResp.Schema}
	diags := state.Set(context.Background(), bsVolumesResourceModel{
		ID:   types.StringValue(id),
		Name: types.StringValue("data"),
		Size: types.Int64Value(10),
		Type: types.StringValue("cloud_nvme1k"),
	})
	require.False(t, diags.HasError(), "%v", diags)
	return state
}

func TestBsVolumesResource_Read(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name          string
		inputID       string
		sdkError      error
		wantError     bool
		wantWarning   bool
		wantStateNull bool
	}{
		{
			name:    "404 removes the resource from the state",
			inputID: "vol-gone",
			sdkError: &clientSDK.HTTPError{
				StatusCode: http.StatusNotFound,
				Status:     "404 Not Found",
				Body:       []byte(`{"error":"not found"}`),
				Response:   &http.Response{Header: http.Header{}},
			},
			wantWarning:   true,
			wantStateNull: true,
		},
		{
			name:      "other errors keep the resource in the state",
			inputID:   "vol-err",
			sdkError:  errors.New("api error"),
			wantError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()

			mockSvc := &mockVolumeService{}
			mockSvc.On("Get", ctx, tt.inputID, []string{storageSDK.VolumeTypeExpand}).
				Return(nil, tt.sdkError)

			r := &bsVolumes{bsVolumes: mockSvc}
			state := volumeReadState(t, r, tt.inputID)
			resp := &resource.ReadResponse{State: state}

			r.Read(ctx, resource.ReadRequest{State: state}, resp)

			assert.Equal(t, tt.wantError, resp.Diagnostics.HasError(), "%v", resp.Diagnostics)
			assert.Equal(t, tt.wantWarning, resp.Diagnostics.WarningsCount() > 0, "%v", resp.Diagnostics)
			assert.Equal(t, tt.wantStateNull, resp.State.Raw.IsNull())
			mockSvc.AssertExpectations(t)
		})
	}
}
