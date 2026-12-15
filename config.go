package main

import (
	"fmt"
	"os"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config represents the application configuration
type Config struct {
	Server struct {
		// Bind is the address to listen on. Keep 127.0.0.1 so the app is only
		// reachable through the hub, which enforces login.
		Bind string `yaml:"bind"`
		Port int    `yaml:"port"`
	} `yaml:"server"`

	Database struct {
		// When disabled, devices go to devices.yaml and metrics to CSV files
		Enabled  bool   `yaml:"enabled"`
		Host     string `yaml:"host"`
		Port     int    `yaml:"port"`
		Name     string `yaml:"name"`
		User     string `yaml:"user"`
		Password string `yaml:"password"`
		// Raw 60-second metrics older than this are deleted; hourly rollups are kept
		RetentionDays int `yaml:"retention_days"`
	} `yaml:"database"`

	Network struct {
		// Subnet and Subnets are combined; Subnet is kept for older configs
		Subnet      string   `yaml:"subnet"`
		Subnets     []string `yaml:"subnets"`
		PingTimeout int      `yaml:"ping_timeout"`
		PingWorkers int      `yaml:"ping_workers"`
	} `yaml:"network"`

	SNMP struct {
		Version     string   `yaml:"version"`
		Communities []string `yaml:"communities"`
		Port        int      `yaml:"port"`
		Timeout     int      `yaml:"timeout"`
		Retries     int      `yaml:"retries"`
	} `yaml:"snmp"`

	OIDs map[string]string `yaml:"oids"`

	Output struct {
		DevicesFile string `yaml:"devices_file"`
		Verbose     bool   `yaml:"verbose"`
	} `yaml:"output"`

	Scheduler struct {
		Enabled         bool `yaml:"enabled"`
		IntervalMinutes int  `yaml:"interval_minutes"`
	} `yaml:"scheduler"`

	Poller struct {
		Enabled         bool   `yaml:"enabled"`
		IntervalSeconds int    `yaml:"interval_seconds"`
		CSVDir          string `yaml:"csv_dir"`
	} `yaml:"poller"`

	WeatherWatch WeatherWatchConfig `yaml:"weather_watch"`
}

// WeatherWatchConfig drives the WX station alert banner (wxwatch.go)
type WeatherWatchConfig struct {
	Enabled bool `yaml:"enabled"`
	// MyWeatherDash's station status endpoint
	StationURL string `yaml:"station_url"`
	// WX Pi address for the SNMP reachability check ("" skips it)
	StationIP       string `yaml:"station_ip"`
	IntervalSeconds int    `yaml:"interval_seconds"`
	// Alert when the newest weather record is older than this
	StaleMinutes int `yaml:"stale_minutes"`
}

// LoadConfig reads and parses the YAML configuration file
func LoadConfig(filename string) (*Config, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		return nil, fmt.Errorf("failed to read config file: %w", err)
	}

	var config Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return nil, fmt.Errorf("failed to parse config file: %w", err)
	}

	// Set defaults if not specified
	if config.Server.Bind == "" {
		config.Server.Bind = "127.0.0.1"
	}
	if config.Server.Port == 0 {
		config.Server.Port = 8082
	}
	if config.Database.Host == "" {
		config.Database.Host = "127.0.0.1"
	}
	if config.Database.Port == 0 {
		config.Database.Port = 3306
	}
	if config.Database.Name == "" {
		config.Database.Name = "snmp_db"
	}
	if config.Database.User == "" {
		config.Database.User = "snmp_app"
	}
	if config.Database.RetentionDays <= 0 {
		config.Database.RetentionDays = 90
	}
	if config.Network.PingTimeout == 0 {
		config.Network.PingTimeout = 1
	}
	if config.Network.PingWorkers == 0 {
		config.Network.PingWorkers = 50
	}
	if config.SNMP.Port == 0 {
		config.SNMP.Port = 161
	}
	if config.SNMP.Timeout == 0 {
		config.SNMP.Timeout = 2
	}
	if config.Output.DevicesFile == "" {
		config.Output.DevicesFile = "devices.yaml"
	}
	if config.Scheduler.IntervalMinutes == 0 {
		config.Scheduler.IntervalMinutes = 60
	}
	if config.Poller.IntervalSeconds == 0 {
		config.Poller.IntervalSeconds = 60
	}
	if config.Poller.CSVDir == "" {
		config.Poller.CSVDir = "metrics"
	}
	if config.WeatherWatch.StationURL == "" {
		config.WeatherWatch.StationURL = "http://127.0.0.1:8081/api/station"
	}
	if config.WeatherWatch.IntervalSeconds <= 0 {
		config.WeatherWatch.IntervalSeconds = 60
	}
	if config.WeatherWatch.StaleMinutes <= 0 {
		config.WeatherWatch.StaleMinutes = 15
	}

	return &config, nil
}

// DeviceDatabase represents the devices YAML file
type DeviceDatabase struct {
	Devices []Device `yaml:"devices"`
}

// LoadDevices reads the devices database
func LoadDevices(filename string) (*DeviceDatabase, error) {
	data, err := os.ReadFile(filename)
	if err != nil {
		// File doesn't exist yet, return empty database
		if os.IsNotExist(err) {
			return &DeviceDatabase{Devices: []Device{}}, nil
		}
		return nil, fmt.Errorf("failed to read devices file: %w", err)
	}

	var db DeviceDatabase
	if err := yaml.Unmarshal(data, &db); err != nil {
		return nil, fmt.Errorf("failed to parse devices file: %w", err)
	}

	return &db, nil
}

// SaveDevices writes the devices database
func SaveDevices(filename string, db *DeviceDatabase) error {
	data, err := yaml.Marshal(db)
	if err != nil {
		return fmt.Errorf("failed to marshal devices: %w", err)
	}

	err = os.WriteFile(filename, data, 0644)
	if err != nil {
		return fmt.Errorf("failed to write devices file: %w", err)
	}

	return nil
}

// MergeDevice adds or updates a device in the database
func (db *DeviceDatabase) MergeDevice(device Device) {
	// Look for existing device by IP
	for i, existing := range db.Devices {
		if existing.IP == device.IP {
			// Update existing device but preserve some fields if new ones are empty
			if device.Hostname != "" {
				existing.Hostname = device.Hostname
			}
			if device.Description != "" {
				existing.Description = device.Description
			}
			if device.Contact != "" {
				existing.Contact = device.Contact
			}
			if device.Location != "" {
				existing.Location = device.Location
			}
			if device.Community != "" {
				existing.Community = device.Community
			}
			existing.Uptime = device.Uptime
			existing.LastSeen = device.LastSeen
			existing.Latency = device.Latency

			db.Devices[i] = existing
			return
		}
	}

	// New device, add to database
	db.Devices = append(db.Devices, device)
}

// GetSubnets returns every configured subnet (subnet + subnets), de-duplicated
func (c *Config) GetSubnets() []string {
	var subnets []string
	seen := map[string]bool{}
	for _, s := range append([]string{c.Network.Subnet}, c.Network.Subnets...) {
		s = strings.TrimSpace(s)
		if s == "" || seen[s] {
			continue
		}
		seen[s] = true
		subnets = append(subnets, s)
	}
	return subnets
}

// GetPingTimeout returns ping timeout as duration
func (c *Config) GetPingTimeout() time.Duration {
	return time.Duration(c.Network.PingTimeout) * time.Second
}

// GetSNMPTimeout returns SNMP timeout as duration
func (c *Config) GetSNMPTimeout() time.Duration {
	return time.Duration(c.SNMP.Timeout) * time.Second
}
