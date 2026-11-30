// internal/provider/provider.go
package provider

import (
	"context"
	"math"
	"time"
)

type Provider interface {
	SearchOffers(ctx context.Context, f OfferFilter) ([]Offer, error)
	CreateInstance(ctx context.Context, r CreateRequest) (InstanceID, error)
	GetInstance(ctx context.Context, id InstanceID) (Instance, error)
	ListInstances(ctx context.Context, labelPrefix string) ([]Instance, error)
	DestroyInstance(ctx context.Context, id InstanceID) error
	Balance(ctx context.Context) (Money, error)
	SearchVolumeOffers(ctx context.Context, machineIDs []int64, minSizeGB int) ([]VolumeOffer, error)
	ListVolumes(ctx context.Context, labelPrefix string) ([]Volume, error)
	DeleteVolume(ctx context.Context, id VolumeID) error
}

type InstanceID int64

type VolumeID int64

// VolumeOffer is a machine's offer to host a new volume; its price is
// separate from the GPU offer's storage price.
type VolumeOffer struct {
	ID, MachineID     int64
	StoragePerGBMonth Money
	DiskSpaceGB       float64
}

type Volume struct {
	ID        VolumeID
	Label     string
	MachineID int64
	Status    string
	SizeGB    float64
	Instances []InstanceID
}

// VolumeAttach mounts a volume on the new instance: CreateNew makes one
// from the volume offer ID, otherwise ID is an existing volume's id.
type VolumeAttach struct {
	CreateNew bool
	ID        int64
	SizeGB    int
	MountPath string
	Name      string
}

// Money is micro-USD; avoids float drift when the ledger sums many values.
type Money int64

func (m Money) USD() float64 { return float64(m) / 1e6 }

func FromUSD(x float64) Money { return Money(math.Round(x * 1e6)) }

const (
	RentalOnDemand      = "ondemand"
	RentalInterruptible = "interruptible"
)

type OfferFilter struct {
	GPUNames             []string
	NumGPUs              int
	MinGPURAMMiB         int
	MinCPUCores          int
	MinCPURAMGB          int
	MinDiskGB            int // also the disk created and the storage priced into dph_total
	MinReliability       float64
	MinInetDownMbps      float64
	MinDiskBwMBps        float64
	MinCUDA              float64
	Geolocation          []string
	MaxHourly            Money
	MaxDownloadPerGB     Money
	MaxStoragePerGBMonth Money
	ExcludeMachineIDs    []int64
	ExcludeHostIDs       []int64
	ExcludeCountries     []string
	RentalType           string // empty means on-demand
}

type Offer struct {
	ID, MachineID, HostID                                  int64
	GPUName, Geolocation                                   string
	NumGPUs                                                int
	Hourly                                                 Money // dph_total: GPU plus storage for the search's allocated_storage
	DphBase, DownloadPerGB, UploadPerGB, StoragePerGBMonth Money
	MinBid, BidPrice                                       Money // BidPrice is set only by Reprice
	DiskSpaceGB                                            float64
	Reliability, InetDownMbps, DiskBwMBps, CUDAMaxGood     float64
	GPURAMMiB                                              int
	GPUMemBwGBps, DLPerf                                   float64
}

type CreateRequest struct {
	OfferID  int64
	Image    string
	DiskGB   int
	RunType  string
	Env      map[string]string
	Onstart  string
	Label    string
	Volume   *VolumeAttach
	BidPrice Money
}

type InstanceStatus int

const (
	StatusOther InstanceStatus = iota
	StatusRunning
	StatusExited
	StatusOffline
	StatusUnknown
	StatusOutbid
)

func (s InstanceStatus) Terminal() bool {
	switch s {
	case StatusExited, StatusOffline, StatusUnknown, StatusOutbid:
		return true
	default:
		return false
	}
}

// MapStatus turns Vast's actual_status string into InstanceStatus; any
// string not in this table is non-terminal, with the raw value preserved.
// Only "stopped" on a bid instance is an outbid: a bid instance still loading is a slow host.
func MapStatus(raw string, isBid bool) InstanceStatus {
	switch raw {
	case "running":
		return StatusRunning
	case "exited":
		return StatusExited
	case "offline":
		return StatusOffline
	case "unknown":
		return StatusUnknown
	case "stopped":
		if isBid {
			return StatusOutbid
		}
		return StatusOther
	default:
		return StatusOther
	}
}

type Instance struct {
	ID                InstanceID
	Label, StatusMsg  string
	Status            InstanceStatus
	RawStatus         string
	IntendedStatus    string
	IsBid             bool
	MachineID         int64
	PublicIP, SSHHost string
	SSHPort           int
	Hourly            Money
	StartedAt         time.Time
}
