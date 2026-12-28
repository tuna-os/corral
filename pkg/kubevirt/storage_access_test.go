package kubevirt

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"

	"github.com/tuna-os/corral/pkg/shell"
	"github.com/tuna-os/corral/pkg/types"
)

type appliedVolumeSpec struct {
	Kind             string
	Name             string
	StorageClassName string
	AccessModes      []string
	VolumeMode       string
}

func collectAppliedVolumes(t *testing.T, r *shell.Fake) []appliedVolumeSpec {
	t.Helper()
	var vols []appliedVolumeSpec
	for _, call := range r.Calls() {
		if call.Name != "kubectl" || len(call.Args) == 0 || call.Args[0] != "apply" {
			continue
		}
		var obj struct {
			Kind     string `json:"kind"`
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
			Spec struct {
				AccessModes      []string `json:"accessModes"`
				StorageClassName string   `json:"storageClassName"`
				VolumeMode       string   `json:"volumeMode"`
				PVC              *struct {
					AccessModes      []string `json:"accessModes"`
					StorageClassName string   `json:"storageClassName"`
					VolumeMode       string   `json:"volumeMode"`
				} `json:"pvc"`
			} `json:"spec"`
		}
		if err := json.Unmarshal([]byte(call.Stdin), &obj); err != nil {
			t.Fatalf("unmarshal applied manifest: %v\n%s", err, call.Stdin)
		}
		switch obj.Kind {
		case "PersistentVolumeClaim":
			vols = append(vols, appliedVolumeSpec{
				Kind:             obj.Kind,
				Name:             obj.Metadata.Name,
				StorageClassName: obj.Spec.StorageClassName,
				AccessModes:      obj.Spec.AccessModes,
				VolumeMode:       obj.Spec.VolumeMode,
			})
		case "DataVolume":
			if obj.Spec.PVC == nil {
				t.Fatalf("DataVolume %s missing spec.pvc", obj.Metadata.Name)
			}
			vols = append(vols, appliedVolumeSpec{
				Kind:             obj.Kind,
				Name:             obj.Metadata.Name,
				StorageClassName: obj.Spec.PVC.StorageClassName,
				AccessModes:      obj.Spec.PVC.AccessModes,
				VolumeMode:       obj.Spec.PVC.VolumeMode,
			})
		}
	}
	return vols
}

func newTestISOServer(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", fmt.Sprintf("%d", 4<<30))
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return srv.URL + "/installer.iso"
}

func TestCreateVM_AccessModes(t *testing.T) {
	isoURL := newTestISOServer(t)

	const defaultCEPHJSON = `{"items":[
		{"metadata":{"name":"local-path"}},
		{"metadata":{"name":"ceph-block","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}
	]}`
	const onlyCEPHDefaultJSON = `{"items":[
		{"metadata":{"name":"ceph-block","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}
	]}`
	const rwxFilesystemProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany","ReadWriteOnce"]}]}}`
	const rwxBlockProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany"],"volumeMode":"Block"},{"accessModes":["ReadWriteOnce"],"volumeMode":"Filesystem"}]}}`
	const rwoProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteOnce"]}]}}`

	tests := []struct {
		name           string
		scListJSON     string
		storageProfile map[string]string
		opts           types.CreateOpts
		want           []appliedVolumeSpec
	}{
		{
			name:           "blank boot PVC uses RWX when default SC profile supports it",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm1", Namespace: "tailvm", Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "PersistentVolumeClaim", Name: "vm1-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
			},
		},
		{
			name:           "blank boot PVC sets Block volumeMode when StorageProfile only supports RWX in Block mode",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": rwxBlockProfile},
			opts:           types.CreateOpts{Name: "vm1", Namespace: "tailvm", Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "PersistentVolumeClaim", Name: "vm1-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}, VolumeMode: "Block"},
			},
		},
		{
			name:           "ISO DV and boot PVC both use RWX when StorageProfile supports it",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm2", Namespace: "tailvm", ISO: isoURL, Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "vm2-iso", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
				{Kind: "PersistentVolumeClaim", Name: "vm2-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
			},
		},
		{
			name:           "ImportURL DataVolume uses RWX when StorageProfile supports it",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm3", Namespace: "tailvm", ImportURL: isoURL, Disk: "30G"},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "vm3-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
			},
		},
		{
			name:           "ContainerDisk with data PVC uses RWX when StorageProfile supports it",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm4", Namespace: "tailvm", ContainerDisk: "quay.io/containerdisks/fedora:41", Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "PersistentVolumeClaim", Name: "vm4-data", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
			},
		},
		{
			name:           "explicit StorageClass override selects its own StorageProfile",
			scListJSON:     defaultCEPHJSON,
			storageProfile: map[string]string{"local-path": rwoProfile, "ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm5", Namespace: "tailvm", StorageClass: "ceph-block", Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "PersistentVolumeClaim", Name: "vm5-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
			},
		},
		{
			name:           "falls back to RWO when StorageProfile only supports RWO",
			scListJSON:     defaultCEPHJSON,
			storageProfile: map[string]string{"local-path": rwoProfile, "ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm6", Namespace: "tailvm", Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "PersistentVolumeClaim", Name: "vm6-disk", StorageClassName: "local-path", AccessModes: []string{"ReadWriteOnce"}},
			},
		},
		{
			name:           "falls back to RWO when StorageProfile is absent",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: nil,
			opts:           types.CreateOpts{Name: "vm7", Namespace: "tailvm", ISO: isoURL, Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "vm7-iso", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
				{Kind: "PersistentVolumeClaim", Name: "vm7-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
			},
		},
		{
			name:           "falls back to RWO when StorageProfile has empty claimPropertySets",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": `{"status":{}}`},
			opts:           types.CreateOpts{Name: "vm8", Namespace: "tailvm", ImportURL: isoURL, Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "vm8-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
			},
		},
		{
			name:       "falls back to RWO when no StorageClass is selected",
			scListJSON: `{"items":[]}`,
			opts:       types.CreateOpts{Name: "vm9", Namespace: "tailvm", Disk: "20G"},
			want: []appliedVolumeSpec{
				{Kind: "PersistentVolumeClaim", Name: "vm9-disk", AccessModes: []string{"ReadWriteOnce"}},
			},
		},
		{
			name:           "existing PVC is left unchanged without creating or altering PVCs",
			scListJSON:     onlyCEPHDefaultJSON,
			storageProfile: map[string]string{"ceph-block": rwxFilesystemProfile},
			opts:           types.CreateOpts{Name: "vm10", Namespace: "tailvm", PVC: "existing-pvc"},
			want:           nil,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, r := newFeaturesFake(t)
			applyOK(r)
			r.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, tc.scListJSON, nil)
			for sc, body := range tc.storageProfile {
				r.AddResponseKV("kubectl", []string{"get", "storageprofile", sc, "-o", "json"}, body, nil)
			}

			if err := CreateVM(tc.opts); err != nil {
				t.Fatalf("CreateVM: %v", err)
			}
			got := collectAppliedVolumes(t, r)
			if len(got) != len(tc.want) {
				t.Fatalf("applied %d volumes (%+v), want %d (%+v)", len(got), got, len(tc.want), tc.want)
			}
			for i := range tc.want {
				if got[i].Kind != tc.want[i].Kind ||
					got[i].Name != tc.want[i].Name ||
					got[i].StorageClassName != tc.want[i].StorageClassName ||
					got[i].VolumeMode != tc.want[i].VolumeMode ||
					!slices.Equal(got[i].AccessModes, tc.want[i].AccessModes) {
					t.Errorf("volume[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestCreateWindowsVM_AccessModes(t *testing.T) {
	isoURL := newTestISOServer(t)

	const defaultCEPHJSON = `{"items":[
		{"metadata":{"name":"ceph-block","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}
	]}`
	const rwxFilesystemProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany","ReadWriteOnce"]}]}}`
	const rwxBlockProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany"],"volumeMode":"Block"}]}}`
	const rwoProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteOnce"]}]}}`

	tests := []struct {
		name           string
		scListJSON     string
		storageProfile map[string]string
		want           []appliedVolumeSpec
	}{
		{
			name:           "RWX supported in StorageProfile",
			scListJSON:     defaultCEPHJSON,
			storageProfile: map[string]string{"ceph-block": rwxFilesystemProfile},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "win-iso", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
				{Kind: "PersistentVolumeClaim", Name: "win-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}},
			},
		},
		{
			name:           "RWX supported in Block mode only",
			scListJSON:     defaultCEPHJSON,
			storageProfile: map[string]string{"ceph-block": rwxBlockProfile},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "win-iso", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}, VolumeMode: "Block"},
				{Kind: "PersistentVolumeClaim", Name: "win-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteMany"}, VolumeMode: "Block"},
			},
		},
		{
			name:           "RWO only StorageProfile",
			scListJSON:     defaultCEPHJSON,
			storageProfile: map[string]string{"ceph-block": rwoProfile},
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "win-iso", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
				{Kind: "PersistentVolumeClaim", Name: "win-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
			},
		},
		{
			name:       "missing StorageProfile falls back to RWO",
			scListJSON: defaultCEPHJSON,
			want: []appliedVolumeSpec{
				{Kind: "DataVolume", Name: "win-iso", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
				{Kind: "PersistentVolumeClaim", Name: "win-disk", StorageClassName: "ceph-block", AccessModes: []string{"ReadWriteOnce"}},
			},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, r := newFeaturesFake(t)
			applyOK(r)
			r.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, tc.scListJSON, nil)
			for sc, body := range tc.storageProfile {
				r.AddResponseKV("kubectl", []string{"get", "storageprofile", sc, "-o", "json"}, body, nil)
			}

			if _, err := CreateWindowsVM("win", "tailvm", isoURL, "64Gi", "8Gi", 4, false); err != nil {
				t.Fatalf("CreateWindowsVM: %v", err)
			}
			got := collectAppliedVolumes(t, r)
			if len(got) != len(tc.want) {
				t.Fatalf("applied %d volumes (%+v), want %d (%+v)", len(got), got, len(tc.want), tc.want)
			}
			for i := range tc.want {
				if got[i].Kind != tc.want[i].Kind ||
					got[i].Name != tc.want[i].Name ||
					got[i].StorageClassName != tc.want[i].StorageClassName ||
					got[i].VolumeMode != tc.want[i].VolumeMode ||
					!slices.Equal(got[i].AccessModes, tc.want[i].AccessModes) {
					t.Errorf("volume[%d] = %+v, want %+v", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestAddVolume_And_ImportDataVolume_AccessModes(t *testing.T) {
	isoURL := newTestISOServer(t)

	const defaultCEPHJSON = `{"items":[
		{"metadata":{"name":"ceph-block","annotations":{"storageclass.kubernetes.io/is-default-class":"true"}}}
	]}`
	const rwxProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteMany","ReadWriteOnce"]}]}}`
	const rwoProfile = `{"status":{"claimPropertySets":[{"accessModes":["ReadWriteOnce"]}]}}`

	for _, tc := range []struct {
		name           string
		storageProfile string
		wantMode       string
	}{
		{"RWX supported", rwxProfile, "ReadWriteMany"},
		{"RWO only", rwoProfile, "ReadWriteOnce"},
	} {
		t.Run("AddVolume/"+tc.name, func(t *testing.T) {
			c, r := newFeaturesFake(t)
			applyOK(r)
			r.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, defaultCEPHJSON, nil)
			r.AddResponseKV("kubectl", []string{"get", "storageprofile", "ceph-block", "-o", "json"}, tc.storageProfile, nil)
			r.AddPrefixResponse("/fake/bin/virtctl addvolume web --volume-name=web-hp-", "", nil)

			if _, err := c.AddVolume("web", "10Gi"); err != nil {
				t.Fatalf("AddVolume: %v", err)
			}
			got := collectAppliedVolumes(t, r)
			if len(got) != 1 || !slices.Equal(got[0].AccessModes, []string{tc.wantMode}) {
				t.Fatalf("AddVolume applied %+v, want accessMode %s", got, tc.wantMode)
			}
		})

		t.Run("ImportDataVolume/"+tc.name, func(t *testing.T) {
			_, r := newFeaturesFake(t)
			applyOK(r)
			r.AddResponseKV("kubectl", []string{"get", "sc", "-o", "json"}, defaultCEPHJSON, nil)
			r.AddResponseKV("kubectl", []string{"get", "storageprofile", "ceph-block", "-o", "json"}, tc.storageProfile, nil)

			if err := ImportDataVolume("fedora", "tailvm", isoURL, "10Gi"); err != nil {
				t.Fatalf("ImportDataVolume: %v", err)
			}
			got := collectAppliedVolumes(t, r)
			if len(got) != 1 || !slices.Equal(got[0].AccessModes, []string{tc.wantMode}) {
				t.Fatalf("ImportDataVolume applied %+v, want accessMode %s", got, tc.wantMode)
			}
		})
	}
}
