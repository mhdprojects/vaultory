package domain

type DBType string

const (
	Postgres DBType = "postgres"
	MySQL    DBType = "mysql"
	MariaDB  DBType = "mariadb"
)

func (t DBType) Valid() bool { return t == Postgres || t == MySQL || t == MariaDB }

// DBTarget adalah koneksi database dengan password sudah didekripsi (hanya hidup di memori).
type DBTarget struct {
	Type     DBType
	Host     string
	Port     int
	User     string
	Password string
	Database string
	TLSMode  string // "disable" | "require" | "verify-full"; kosong = disable
	ToolDir  string // folder utilitas native; kosong = cari di PATH
}

type Stage string

const (
	StageNone       Stage = ""
	StageDumping    Stage = "dumping"
	StageArchiving  Stage = "archiving"
	StageValidating Stage = "validating"
	StageUploading  Stage = "uploading"
)

type HealthStatus string

const (
	Healthy   HealthStatus = "healthy"
	Degraded  HealthStatus = "degraded"
	Unhealthy HealthStatus = "unhealthy"
)

type HealthResult struct {
	Status        HealthStatus `json:"status"`
	LatencyMS     int64        `json:"latency_ms"`
	ServerVersion string       `json:"server_version"`
	ToolVersion   string       `json:"tool_version"`
	Message       string       `json:"message"`
}
