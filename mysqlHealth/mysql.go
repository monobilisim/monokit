//go:build linux

package mysqlHealth

import (
	"bytes"
	"database/sql"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"github.com/go-ini/ini"
	_ "github.com/go-sql-driver/mysql"      // Keep anonymous import for side effects
	_mysql "github.com/go-sql-driver/mysql" // Import with alias
	"github.com/monobilisim/monokit/common"
	issues "github.com/monobilisim/monokit/common/redmine/issues"
	"github.com/rs/zerolog/log"
)

var Connection *sql.DB

// connConfig stores the go-sql-driver config used for the last successful
// ParseMyCnfAndConnect call, so peer Galera node connections can reuse the
// same credentials with only the Addr swapped.
var connConfig *_mysql.Config

func mariadbOrMysql() string {
	_, err := exec.LookPath("/usr/bin/mysql")
	if err != nil {
		return "mariadb"
	}
	return "mysql"
}

// defaultMyCnfPaths is the MySQL/MariaDB default option file search order on
// Linux, used when the server binary's --help output can't be read.
var defaultMyCnfPaths = []string{"/etc/my.cnf", "/etc/mysql/my.cnf", "~/.my.cnf"}

func expandDefaultMyCnfPaths() []string {
	home := os.Getenv("HOME")
	if home == "" {
		if h, err := os.UserHomeDir(); err == nil {
			home = h
		}
	}

	paths := make([]string, 0, len(defaultMyCnfPaths))
	for _, p := range defaultMyCnfPaths {
		if strings.HasPrefix(p, "~") {
			if home == "" {
				continue
			}
			p = strings.Replace(p, "~", home, 1)
		}
		paths = append(paths, p)
	}
	return paths
}

func FindMyCnf() []string {
	daemonBinary := "/usr/sbin/" + mariadbOrMysql() + "d"
	_, err := exec.LookPath(daemonBinary)
	if err != nil {
		log.Debug().Str("binary", daemonBinary).Err(err).Msg("Daemon binary not found; using default my.cnf paths")
		return expandDefaultMyCnfPaths()
	}

	// The exit status is not trusted: e.g. MariaDB prints the option file list
	// and then exits 1 with "Can't initialize timers" when it can't create
	// threads (RLIMIT_NPROC of the mysql user already exhausted by the running
	// server). Use the list whenever it was printed.
	cmd := exec.Command(daemonBinary, "--verbose", "--help")
	output, runErr := cmd.CombinedOutput()

	lines := strings.Split(string(output), "\n")
	for i, line := range lines {
		if strings.Contains(line, "Default options") && i+1 < len(lines) {
			if paths := strings.Fields(strings.Replace(lines[i+1], "~", os.Getenv("HOME"), 1)); len(paths) > 0 {
				if runErr != nil {
					log.Debug().Err(runErr).Str("binary", daemonBinary).Msg("Daemon --help exited with an error but printed the option file list; using it")
				}
				return paths
			}
		}
	}

	log.Warn().Err(runErr).Str("binary", daemonBinary).Strs("fallback", defaultMyCnfPaths).Msg("Could not read option file list from daemon --help; using default my.cnf paths")
	return expandDefaultMyCnfPaths()
}

func ParseMyCnfAndConnect(profile string) (string, error) {
	var host, port, dbname, user, password, socket string
	var found bool
	var finalConn string
	var lastErr error // Store the last connection/ping error

	// Close any lingering global connection before starting
	if Connection != nil {
		Connection.Close()
		Connection = nil
	}

	cnfPaths := FindMyCnf()
	if cnfPaths == nil || len(cnfPaths) == 0 {
		return "", fmt.Errorf("could not find any my.cnf paths")
	}

	for _, path := range cnfPaths {
		if _, err := os.Stat(path); err == nil {
			cfg, err := ini.LoadSources(ini.LoadOptions{AllowBooleanKeys: true}, path)
			if err != nil {
				// Log or store this error, but continue trying other paths
				log.Debug().
					Str("component", "mysqlHealth").
					Str("function", "ParseMyCnfAndConnect").
					Str("path", path).
					Err(err).
					Msg("Error loading config file")
				lastErr = fmt.Errorf("error loading config file %s: %w", path, err)
				continue
			}

			for _, s := range cfg.Sections() {
				// Ensure section name matches the requested profile exactly or is the default "[client]" if profile is "client"
				// Allow broader matching if profile is empty (though current usage specifies "client")
				sectionName := s.Name()
				isMatch := false
				if profile == "" {
					isMatch = true // Match any section if profile is empty
				} else if sectionName == profile {
					isMatch = true // Exact match
				} else if (profile == "client" && sectionName == "client") || (profile == "client-server" && sectionName == "client-server") {
					isMatch = true // Specific case for default client profile
				} else if strings.HasPrefix(sectionName, profile) && sectionName != "DEFAULT" {
					// Optional: Allow prefix matching if needed, but exact match is safer
					// isMatch = true
				}

				if !isMatch {
					continue
				}

				// Reset vars for each profile attempt
				host = s.Key("host").String()
				port = s.Key("port").String()
				// dbname = s.Key("database").String() // Standard key is 'database' not 'dbname'
				dbname = s.Key("database").String()
				user = s.Key("user").String()
				password = s.Key("password").String()
				socket = s.Key("socket").String()
				currentConnStr := "" // Use a local var for the connection string attempt

				// Construct DSN (Data Source Name)
				// Format: username:password@protocol(address)/dbname?param=value
				// Reference: https://github.com/go-sql-driver/mysql#dsn-data-source-name
				config := _mysql.NewConfig()                     // Use imported driver's config struct for correctness
				config.Net = "tcp"                               // Default to TCP
				config.Addr = fmt.Sprintf("%s:%s", host, "3306") // Default port
				config.User = user
				config.Passwd = password
				config.DBName = dbname
				config.AllowNativePasswords = true // Often needed

				if socket != "" {
					config.Net = "unix"
					config.Addr = socket
					// User/Password/DBName already set
				} else { // No socket defined, try host
					if host == "" { // Host is also empty, default it
						host = "127.0.0.1"
						log.Debug().
							Str("component", "mysqlHealth").
							Str("function", "ParseMyCnfAndConnect").
							Str("profile", s.Name()).
							Str("path", path).
							Str("host", host).
							Msg("Host not specified for profile, defaulting to 127.0.0.1")
					}
					// Now host is guaranteed to be non-empty (either original or defaulted)
					config.Net = "tcp"
					if port != "" {
						config.Addr = fmt.Sprintf("%s:%s", host, port)
					} else {
						config.Addr = fmt.Sprintf("%s:%s", host, "3306") // Use default port if not specified
					}
					// User/Password/DBName already set
				}

				// Validate required fields before attempting connection
				if config.User == "" {
					log.Debug().
						Str("component", "mysqlHealth").
						Str("function", "ParseMyCnfAndConnect").
						Str("profile", s.Name()).
						Str("path", path).
						Msg("Defaulting user for 'root' profile")
					config.User = "root" // Default to 'root' if no user specified
				}

				currentConnStr = config.FormatDSN()

				// Attempt to connect and ping with the current profile's details
				tempDb, err := sql.Open("mysql", currentConnStr)
				if err != nil {
					lastErr = fmt.Errorf("error opening connection for profile [%s] in %s (DSN: %s): %w", s.Name(), path, currentConnStr, err)
					log.Debug().Msg(lastErr.Error())
					if tempDb != nil {
						tempDb.Close()
					} // Close if open failed but returned a non-nil db
					continue // Try next profile
				}

				// Set connection timeouts before pinging
				tempDb.SetConnMaxLifetime(time.Minute * 3)
				tempDb.SetMaxOpenConns(10)
				tempDb.SetMaxIdleConns(10)

				pingErr := tempDb.Ping()
				if pingErr == nil {
					// Success! Assign to global Connection and return.
					if Connection != nil { // Close previous successful connection if any (shouldn't happen with break)
						Connection.Close()
					}
					Connection = tempDb // Assign the successful connection
					connConfig = config.Clone()
					finalConn = currentConnStr
					found = true
					if os.Getenv("MONOKIT_DEBUG") == "1" || os.Getenv("MONOKIT_DEBUG") == "true" {
						fmt.Println("Connected and pinged MySQL successfully with profile: " + s.Name())
						fmt.Println("Connection string: " + finalConn) // DSN format doesn't include password here
						fmt.Println("MyCnf path: " + path)
					}
					break // Exit inner loop (sections)
				} else {
					// Ping failed, store error, close temp connection, continue loop
					// Log the DSN directly; FormatDSN generally avoids embedding the password.
					lastErr = fmt.Errorf("error pinging connection for profile [%s] in %s (DSN: %s): %w", s.Name(), path, currentConnStr, pingErr)
					log.Debug().
						Str("component", "mysqlHealth").
						Str("function", "ParseMyCnfAndConnect").
						Str("profile", s.Name()).
						Str("path", path).
						Err(lastErr).
						Msg("Error pinging connection")
					tempDb.Close() // Close the connection that failed to ping
					// Continue to the next section
				}
			} // End sections loop

			if found {
				break // Exit outer loop (paths)
			}
		} else {
			// Log if file doesn't exist, might be ignorable depending on FindMyCnf behavior
			// log.Debug().Msg(fmt.Sprintf("Config file not found or not accessible: %s", path))
		}
	} // End paths loop

	if !found {
		// If no connection succeeded, return the last error encountered, or a generic one
		if lastErr != nil {
			// Prepend a generic message to the last specific error
			return "", fmt.Errorf("failed to connect and ping any MySQL profile '%s': %w", profile, lastErr)
		}
		// If lastErr is nil, it means no profiles were even attempted (e.g., FindMyCnf returned empty, or no sections matched)
		return "", fmt.Errorf("no suitable MySQL profile '%s' found or connection failed", profile)
	}

	// Success
	return finalConn, nil
}

// Connect function is now redundant as ParseMyCnfAndConnect handles setting the global Connection
/*
func Connect(connStr string) error {
	db, err := sql.Open("mysql", connStr)
	if err != nil {
		return err
	}
	// Set connection pool settings
	db.SetConnMaxLifetime(time.Minute * 3)
	db.SetMaxOpenConns(10)
	db.SetMaxIdleConns(10)
	Connection = db
	return nil
}
*/

func SelectNow() {
	rows, err := Connection.Query("SELECT NOW() as now")
	if err != nil {
		log.Error().Err(err).Msg("Failed to execute SELECT NOW() query")
		common.AlarmCheckDown("access", "Failed to execute SELECT NOW() query", false, "", "")
		// Update health data
		healthData.ConnectionInfo.Error = err.Error()
		return
	}
	defer rows.Close()

	var now string
	for rows.Next() {
		rows.Scan(&now)
	}

	// Update health data instead of printing
	healthData.ConnectionInfo.ServerTime = now
	common.AlarmCheckUp("access", "MySQL access OK", false)
}

func CheckProcessCount() {
	rows, err := Connection.Query("SHOW PROCESSLIST")
	if err != nil {
		log.Error().Err(err).Msg("Failed to execute SHOW PROCESSLIST query")
		return
	}
	defer rows.Close()

	// Count the rows
	count := 0
	for rows.Next() {
		count++
	}

	maxProcessCount := 100
	if DbHealthConfig.Mysql.Process_limit != 0 {
		maxProcessCount = DbHealthConfig.Mysql.Process_limit
	}

	processPercent := (float64(count) / float64(maxProcessCount)) * 100

	// Update health data
	healthData.ProcessInfo.Total = count
	healthData.ProcessInfo.Limit = maxProcessCount
	healthData.ProcessInfo.ProcessPercent = processPercent

	// Set Exceeded flag based on actual count compared to limit to match UI display
	healthData.ProcessInfo.Exceeded = count > maxProcessCount

	// Still log alarms based on percentage for early warnings
	if processPercent > 90 {
		common.AlarmCheckDown("process count", fmt.Sprintf("Process count > 90%%: %d/%d (%.2f%%)", count, maxProcessCount, processPercent), false, "", "")
	} else {
		common.AlarmCheckUp("process count", fmt.Sprintf("Process count OK: %d/%d (%.2f%%)", count, maxProcessCount, processPercent), false)
	}
}

func InaccessibleClusters() {
	// Check node is part of the cluster
	rows, err := Connection.Query("SELECT @@wsrep_on")
	if err != nil || err == sql.ErrNoRows {
		log.Debug().Msg(fmt.Sprintf("wsrep_on query failed: %v", err))
		return
	}
	defer rows.Close()

	var wsrepOn string
	if rows.Next() {
		if err := rows.Scan(&wsrepOn); err != nil {
			log.Error().Err(err).Msg("Error scanning wsrep_on")
			return
		}
	}

	// If wsrep_on is not ON or 1, this node is not part of a Galera cluster
	if wsrepOn != "ON" && wsrepOn != "1" {
		healthData.ClusterInfo.Status = "Not a cluster node"
		return
	}

	query := "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_cluster_status'"
	rows, err = Connection.Query(query)

	if err != nil || err == sql.ErrNoRows {
		log.Debug().Err(err).Msg("InaccessibleClusters query failed")
		return
	}
	defer rows.Close()

	var variableName, wsrepClusterStatus string
	if rows.Next() {
		if err := rows.Scan(&variableName, &wsrepClusterStatus); err != nil {
			log.Error().Err(err).Msg("Error scanning rows")
			return
		}
	}

	if wsrepClusterStatus != "Primary" {
		common.AlarmCheckDown("cluster status", fmt.Sprintf("Cluster status is not Primary: %s", wsrepClusterStatus), false, "", "")
	} else {
		common.AlarmCheckUp("cluster status", "Cluster status is Primary", false)
	}

	// Check for non-primary nodes in the cluster
	query = "SHOW STATUS WHERE Variable_name='wsrep_cluster_size'"
	rows, err = Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("Error querying wsrep_cluster_size")
		return
	}
	defer rows.Close()

	var clusterSize string
	if rows.Next() {
		if err := rows.Scan(&variableName, &clusterSize); err != nil {
			log.Error().Err(err).Msg("Error scanning wsrep_cluster_size")
			return
		}
	}

	// Parse and store the cluster size
	clusterSizeInt := 0
	fmt.Sscanf(clusterSize, "%d", &clusterSizeInt)
	healthData.ClusterInfo.ClusterSize = clusterSizeInt

	// Count inaccessible nodes
	var inaccessibleCount int = 0
	// Update health data
	healthData.ClusterInfo.InaccessibleCount = inaccessibleCount
}

func CheckClusterStatus() {
	query := "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_cluster_status'"
	rows, err := Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("CheckClusterStatus query failed")
		return
	}
	defer rows.Close()

	var variableName, wsrepClusterStatus string
	if rows.Next() {
		if err := rows.Scan(&variableName, &wsrepClusterStatus); err != nil {
			log.Error().Err(err).Msg("Error scanning rows")
			return
		}
	}

	// Update health data
	healthData.ClusterInfo.Status = wsrepClusterStatus

	if wsrepClusterStatus != "Primary" && wsrepClusterStatus != "Primary-Primary" {
		common.AlarmCheckDown("cluster status", fmt.Sprintf("Cluster status is not Primary or Primary-Primary: %s", wsrepClusterStatus), false, "", "")
	} else {
		common.AlarmCheckUp("cluster status", fmt.Sprintf("Cluster status is %s", wsrepClusterStatus), false)
	}
}

func CheckNodeStatus() {
	query := "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_local_state_comment'"
	rows, err := Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("CheckNodeStatus query failed")
		return
	}
	defer rows.Close()

	var variableName, wsrepLocalStateComment string
	if rows.Next() {
		if err := rows.Scan(&variableName, &wsrepLocalStateComment); err != nil {
			log.Error().Err(err).Msg("Error scanning rows")
			return
		}
	}

	// Get node name
	query = "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_node_name'"
	rows, err = Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("wsrep_node_name query failed")
		return
	}
	defer rows.Close()

	var nodeName string
	if rows.Next() {
		if err := rows.Scan(&variableName, &nodeName); err != nil {
			log.Error().Err(err).Msg("Error scanning node name")
			return
		}
	}

	// Add node to health data
	node := NodeInfo{
		Name:   nodeName,
		Status: wsrepLocalStateComment,
		Active: wsrepLocalStateComment == "Synced",
	}
	healthData.ClusterInfo.Nodes = append(healthData.ClusterInfo.Nodes, node)

	if wsrepLocalStateComment != "Synced" {
		common.AlarmCheckDown("node status", fmt.Sprintf("Node status is not Synced: %s", wsrepLocalStateComment), false, "", "")
	} else {
		common.AlarmCheckUp("node status", "Node status is Synced", false)
	}
}

func CheckClusterSynced() {
	query := "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_local_state_comment'"
	rows, err := Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("CheckClusterSynced query failed")
		return
	}
	defer rows.Close()

	var variableName, wsrepLocalStateComment string
	if rows.Next() {
		if err := rows.Scan(&variableName, &wsrepLocalStateComment); err != nil {
			log.Error().Err(err).Msg("Error scanning rows")
			return
		}
	}

	isSynced := wsrepLocalStateComment == "Synced"
	// Update health data
	healthData.ClusterInfo.Synced = isSynced

	if !isSynced {
		common.AlarmCheckDown("cluster synced", fmt.Sprintf("Cluster is not synced, state: %s", wsrepLocalStateComment), false, "", "")
	} else {
		common.AlarmCheckUp("cluster synced", "Cluster is synced", false)
	}
}

func CheckDB() {
	cmd := exec.Command("/usr/bin/"+mariadbOrMysql(), "--auto-repair", "--all-databases")
	output, err := cmd.CombinedOutput()
	if err != nil {
		log.Error().Err(err).Str("path", "/usr/bin/"+mariadbOrMysql()).Msg("Error running command")
		return
	}

	lines := strings.Split(string(output), "\n")
	tables := make([]string, 0)
	repairingTables := false
	for _, line := range lines {
		if strings.Contains(line, "Repairing tables") {
			repairingTables = true
			continue
		}
		if repairingTables && !strings.HasPrefix(line, " ") {
			tables = append(tables, line)
		}
	}

	if len(tables) > 0 {
		message := fmt.Sprintf("[MySQL - %s] [:info:] MySQL - `%s` result\n", common.Config.Identifier, "/usr/bin/"+mariadbOrMysql()+" --auto-repair --all-databases")
		for _, table := range tables {
			message += table + "\n"
		}
		common.Alarm(message, "", "", false)
	}
}

func CheckCertificationWaiting() {
	// Use a hardcoded default value of 10 since we don't know the correct field name
	var limiter int = 10
	if DbHealthConfig.Mysql.Cluster.Certification_limit != 0 {
		limiter = DbHealthConfig.Mysql.Cluster.Certification_limit
	}

	rows, err := Connection.Query("SELECT COUNT(*) FROM INFORMATION_SCHEMA.PROCESSLIST WHERE STATE LIKE '% for certificate%'")
	if err != nil {
		log.Error().Err(err).Msg("Failed to execute SELECT COUNT(*) FROM INFORMATION_SCHEMA.PROCESSLIST WHERE STATE LIKE '% for certificate%' query")
		return
	}
	defer rows.Close()

	var count int
	for rows.Next() {
		rows.Scan(&count)
	}

	// Update health data
	healthData.CertWaitingInfo.Count = count
	healthData.CertWaitingInfo.Limit = limiter
	healthData.CertWaitingInfo.Exceeded = count > limiter

	if count > limiter {
		msg := fmt.Sprintf("Certification waiting > %d: %d", limiter, count)
		common.AlarmCheckDown("certification waiting", msg, false, "", "")
	} else {
		common.AlarmCheckUp("certification waiting", fmt.Sprintf("Certification waiting OK: %d/%d", count, limiter), false)
	}
}

func CheckReceiveQueue() {
	limit := 10
	if DbHealthConfig.Mysql.Cluster.Receive_queue_limit != 0 {
		limit = DbHealthConfig.Mysql.Cluster.Receive_queue_limit
	}

	query := "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_local_recv_queue'"
	rows, err := Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("CheckReceiveQueue query failed")
		return
	}
	defer rows.Close()

	var name string
	var value string
	if rows.Next() {
		if err := rows.Scan(&name, &value); err != nil {
			log.Error().Err(err).Msg("Error scanning Receive Queue count")
			return
		}
	}

	count, _ := strconv.Atoi(value)

	// Update health data
	healthData.ClusterInfo.ReceiveQueue.Count = count
	healthData.ClusterInfo.ReceiveQueue.Limit = limit
	healthData.ClusterInfo.ReceiveQueue.Exceeded = count > limit

	if count > limit {
		msg := fmt.Sprintf("Galera Receive Queue > %d: %d", limit, count)
		// Only send alarm (webhook), no Redmine issue for Receive Queue as requested
		common.AlarmCheckDown("receive queue", msg, false, "", "")
	} else {
		common.AlarmCheckUp("receive queue", fmt.Sprintf("Receive Queue OK: %d/%d", count, limit), false)
	}
}

func CheckFlowControl() {
	threshold := 0.2
	if DbHealthConfig.Mysql.Cluster.Flow_control_limit != 0 {
		threshold = DbHealthConfig.Mysql.Cluster.Flow_control_limit
	}

	query := "SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_flow_control_paused'"
	rows, err := Connection.Query(query)
	if err != nil {
		log.Error().Err(err).Msg("CheckFlowControl query failed")
		return
	}
	defer rows.Close()

	var name string
	var value string
	if rows.Next() {
		if err := rows.Scan(&name, &value); err != nil {
			log.Error().Err(err).Msg("Error scanning Flow Control Paused value")
			return
		}
	}

	paused, _ := strconv.ParseFloat(value, 64)

	// Update health data
	healthData.ClusterInfo.FlowControlPaused = paused
	healthData.ClusterInfo.FlowControlLimit = threshold

	if paused > threshold {
		msg := fmt.Sprintf("Galera Flow Control Pause Time > %.2f: %.2f", threshold, paused)
		msgTr := fmt.Sprintf("Galera Flow Control Duraklama Süresi > %.2f: %.2f", threshold, paused)
		subject := fmt.Sprintf("%s için Galera Flow Control Duraklama Süresi > %.2f", common.Config.Identifier, threshold)

		common.AlarmCheckDown("flow control", msg, false, "", "")
		issues.CheckDown("flow-control", subject, msgTr, false, 0)
	} else {
		msgTr := fmt.Sprintf("Galera Flow Control Duraklama Süresi < %.2f: %.2f", threshold, paused)
		common.AlarmCheckUp("flow control", "Flow Control OK", false)
		issues.CheckUp("flow-control", msgTr)
	}
}

func checkPMM() {
	// Check if PMM monitoring is enabled in config (default: enabled)
	if DbHealthConfig.Mysql.Pmm_enabled != nil && !*DbHealthConfig.Mysql.Pmm_enabled {
		// PMM check is explicitly disabled in config
		healthData.PMM.Enabled = false
		return
	}

	// Check if PMM monitoring is enabled (assuming we should check PMM status anyway)
	pmmStatus := "Inactive"
	pmmActive := false

	// Check if PMM client is running
	cmd := exec.Command("systemctl", "is-active", "pmm-agent")
	var out bytes.Buffer
	cmd.Stdout = &out
	err := cmd.Run()

	if err == nil && strings.TrimSpace(out.String()) == "active" {
		pmmStatus = "Active"
		pmmActive = true
	}

	// Update health data
	healthData.PMM.Enabled = true
	healthData.PMM.Status = pmmStatus
	healthData.PMM.Active = pmmActive

	if !pmmActive {
		common.AlarmCheckDown("pmm", "PMM client is not active", false, "", "")
	} else {
		common.AlarmCheckUp("pmm", "PMM client is active", false)
	}
}

// discoverPeerAddresses returns Galera peer node addresses (host:port) to
// connect to for cross-node checks, derived from wsrep_incoming_addresses.
// Excludes the local node's own address when it can be matched exactly.
// ponytail: self-filtering is a best-effort string match against connConfig.Addr;
// if the local connection uses a unix socket the local node won't be filtered
// and may be queried twice, which is harmless (same result as the local query).
func discoverPeerAddresses() []string {
	rows, err := Connection.Query("SHOW GLOBAL STATUS WHERE Variable_name = 'wsrep_incoming_addresses'")
	if err != nil {
		log.Debug().Err(err).Msg("discoverPeerAddresses: wsrep_incoming_addresses query failed")
		return nil
	}
	defer rows.Close()

	var variableName, value string
	if rows.Next() {
		if err := rows.Scan(&variableName, &value); err != nil {
			log.Debug().Err(err).Msg("discoverPeerAddresses: error scanning wsrep_incoming_addresses")
			return nil
		}
	}

	// ponytail: some Galera builds have a known bug (MDEV-28868, fixed in
	// 10.4.27/10.5.18/10.6.11+) where wsrep_incoming_addresses reports the
	// port as 0 for every node. Rather than discard those entries (which
	// would silently disable all peer discovery), fall back to the local
	// connection's own port, since Galera cluster members conventionally
	// all listen on the same client port.
	fallbackPort := ""
	if connConfig != nil {
		if idx := strings.LastIndex(connConfig.Addr, ":"); idx != -1 {
			if p := connConfig.Addr[idx+1:]; p != "" && p != "0" {
				fallbackPort = p
			}
		}
	}

	var addrs []string
	for _, part := range strings.Split(value, ",") {
		addr := strings.TrimSpace(part)
		if addr == "" || addr == "AUTO" {
			continue
		}
		host, port := addr, ""
		if idx := strings.LastIndex(addr, ":"); idx != -1 {
			host, port = addr[:idx], addr[idx+1:]
		}
		if host == "" {
			continue
		}
		if (port == "" || port == "0") && fallbackPort != "" {
			port = fallbackPort
		}
		if port == "" || port == "0" {
			continue // no usable port to connect on
		}
		addr = host + ":" + port
		if connConfig != nil && addr == connConfig.Addr {
			continue // self
		}
		addrs = append(addrs, addr)
	}
	return addrs
}

// connectToPeer opens a short-lived connection to a Galera peer node,
// reusing the same credentials (user/password/db) as the local connection.
func connectToPeer(addr string) (*sql.DB, error) {
	if connConfig == nil {
		return nil, fmt.Errorf("no base connection config available to connect to peer %s", addr)
	}
	peerConfig := connConfig.Clone()
	peerConfig.Net = "tcp"
	peerConfig.Addr = addr

	db, err := sql.Open("mysql", peerConfig.FormatDSN())
	if err != nil {
		return nil, fmt.Errorf("opening connection to peer %s: %w", addr, err)
	}
	db.SetConnMaxLifetime(time.Minute * 3)
	db.SetMaxOpenConns(2)
	db.SetMaxIdleConns(1)

	if err := db.Ping(); err != nil {
		db.Close()
		return nil, fmt.Errorf("pinging peer %s: %w", addr, err)
	}
	return db, nil
}

// queryEventStatuses returns a map of "schema.event_name" -> STATUS
// ("ENABLED"/"SLAVESIDE_DISABLED"/"DISABLED") from information_schema.events
// on the given connection.
func queryEventStatuses(db *sql.DB) (map[string]string, error) {
	rows, err := db.Query("SELECT EVENT_SCHEMA, EVENT_NAME, STATUS FROM information_schema.events")
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	result := make(map[string]string)
	for rows.Next() {
		var schema, name, status string
		if err := rows.Scan(&schema, &name, &status); err != nil {
			return nil, err
		}
		result[schema+"."+name] = status
	}
	return result, rows.Err()
}

// getWsrepNodeName returns the wsrep_node_name status variable on the given
// connection. Unlike a connection's address (which depends on how the caller
// reached the node and my.cnf conventions like an absent "host="), this is a
// stable per-node Galera identifier, safe to use for self-detection when
// probing discovered peer addresses that may loop back to the local node.
func getWsrepNodeName(db *sql.DB) (string, error) {
	rows, err := db.Query("SHOW GLOBAL VARIABLES WHERE Variable_name = 'wsrep_node_name'")
	if err != nil {
		return "", err
	}
	defer rows.Close()

	var variableName, nodeName string
	if rows.Next() {
		if err := rows.Scan(&variableName, &nodeName); err != nil {
			return "", err
		}
	}
	return nodeName, rows.Err()
}

// isEventExcluded reports whether the event key ("schema.event_name") is in
// the user-configured Disabled_events allowlist. Config entries may be a bare
// event name (matched against the part after the last "." in key, case-insensitive)
// or a fully-qualified "schema.event_name" (exact match, case-insensitive).
func isEventExcluded(key string) bool {
	for _, d := range DbHealthConfig.Mysql.Disabled_events {
		if strings.EqualFold(d, key) {
			return true
		}
		if !strings.Contains(d, ".") {
			if idx := strings.LastIndex(key, "."); idx != -1 && strings.EqualFold(d, key[idx+1:]) {
				return true
			}
		}
	}
	return false
}

// CheckEventScheduler verifies that each scheduled event's ENABLE state is
// consistent with the node's role. On a Galera cluster, each event should be
// ENABLED on exactly one node and SLAVESIDE_DISABLED on the rest (Galera
// replicates event DDL but not event_scheduler runtime state, so this
// invariant can silently drift after a failover/restart). On a standalone
// node, every event should simply be ENABLED. Separately, if event_scheduler
// is not ON on this node but it holds ENABLED events, those events will never
// run (on Galera the other nodes have them SLAVESIDE_DISABLED), so that is
// alarmed as its own check. Events listed in Mysql.Disabled_events are
// excluded from all checks. Alarms and opens a Redmine issue on any violation.
// If a Galera peer cannot be reached, only a Zulip alarm naming the
// unreachable peer(s) is sent and the cross-node verdict is skipped.
func CheckEventScheduler() {
	rows, err := Connection.Query("SELECT @@global.event_scheduler")
	if err != nil {
		log.Debug().Err(err).Msg("CheckEventScheduler: event_scheduler query failed")
		return
	}
	var schedulerStatus string
	if rows.Next() {
		if err := rows.Scan(&schedulerStatus); err != nil {
			rows.Close()
			log.Debug().Err(err).Msg("CheckEventScheduler: error scanning event_scheduler")
			return
		}
	}
	rows.Close()

	localEvents, err := queryEventStatuses(Connection)
	if err != nil {
		log.Error().Err(err).Msg("CheckEventScheduler: failed to query local information_schema.events")
		return
	}

	if !strings.EqualFold(schedulerStatus, "ON") {
		var enabledWhileOff []string
		for key, status := range localEvents {
			if !isEventExcluded(key) && status == "ENABLED" {
				enabledWhileOff = append(enabledWhileOff, key)
			}
		}

		// Only render the section when there is something to report; an OFF
		// scheduler with no ENABLED events is a valid configuration.
		healthData.ClusterInfo.EventScheduler.Checked = len(enabledWhileOff) > 0
		healthData.ClusterInfo.EventScheduler.SchedulerStatus = schedulerStatus
		healthData.ClusterInfo.EventScheduler.NodesChecked = 1
		healthData.ClusterInfo.EventScheduler.TotalEvents = len(localEvents)
		healthData.ClusterInfo.EventScheduler.EnabledWhileOff = enabledWhileOff
		healthData.ClusterInfo.EventScheduler.NoneEnabledEvents = nil
		healthData.ClusterInfo.EventScheduler.MultiEnabledEvents = nil
		healthData.ClusterInfo.EventScheduler.OK = len(enabledWhileOff) == 0

		if len(enabledWhileOff) > 0 {
			msg := fmt.Sprintf("event_scheduler is %s but this node has ENABLED events that will not run: %s", schedulerStatus, strings.Join(enabledWhileOff, ", "))
			msgTr := fmt.Sprintf("event_scheduler %s durumda fakat bu node'da çalışmayacak ENABLED event'ler var: %s", schedulerStatus, strings.Join(enabledWhileOff, ", "))
			subject := fmt.Sprintf("%s için Event Scheduler Kapalı", common.Config.Identifier)

			common.AlarmCheckDown("event scheduler off", msg, false, "", "")
			issues.CheckDown("event-scheduler-off", subject, msgTr, false, 0)
		} else {
			common.AlarmCheckUp("event scheduler off", "No ENABLED events on a node with event_scheduler "+schedulerStatus, false)
			issues.CheckUp("event-scheduler-off", "event_scheduler kapalı node'da ENABLED event kalmadı")
		}
		return
	}

	healthData.ClusterInfo.EventScheduler.SchedulerStatus = schedulerStatus
	healthData.ClusterInfo.EventScheduler.EnabledWhileOff = nil
	common.AlarmCheckUp("event scheduler off", "event_scheduler is ON", false)
	issues.CheckUp("event-scheduler-off", "event_scheduler açıldı")

	if !DbHealthConfig.Mysql.Cluster.Enabled {
		var notEnabled []string
		for key, status := range localEvents {
			if isEventExcluded(key) {
				continue
			}
			if status != "ENABLED" {
				notEnabled = append(notEnabled, fmt.Sprintf("%s (%s)", key, status))
			}
		}

		healthData.ClusterInfo.EventScheduler.Checked = true
		healthData.ClusterInfo.EventScheduler.NodesChecked = 1
		healthData.ClusterInfo.EventScheduler.TotalEvents = len(localEvents)
		healthData.ClusterInfo.EventScheduler.NoneEnabledEvents = notEnabled
		healthData.ClusterInfo.EventScheduler.MultiEnabledEvents = nil
		healthData.ClusterInfo.EventScheduler.OK = len(notEnabled) == 0

		if len(notEnabled) > 0 {
			msg := "MySQL event scheduler inconsistency detected: events not ENABLED: " + strings.Join(notEnabled, ", ")
			msgTr := "MySQL event scheduler tutarsızlığı tespit edildi: ENABLED olmayan event'ler: " + strings.Join(notEnabled, ", ")
			subject := fmt.Sprintf("%s için Event Scheduler Tutarsızlığı", common.Config.Identifier)

			common.AlarmCheckDown("event scheduler", msg, false, "", "")
			issues.CheckDown("event-scheduler", subject, msgTr, false, 0)
		} else {
			common.AlarmCheckUp("event scheduler", "All scheduled events are ENABLED", false)
			issues.CheckUp("event-scheduler", "Tüm scheduled event'ler ENABLED durumda")
		}
		return
	}

	localAddr := "local"
	if connConfig != nil && connConfig.Addr != "" {
		localAddr = connConfig.Addr
	}

	// ponytail: wsrep_incoming_addresses may report an address that never
	// matches our own connConfig.Addr (e.g. my.cnf has no explicit host=, so
	// the local connection defaults to loopback while peers are discovered
	// via a real interface IP). Address-string self-exclusion alone can
	// therefore fail and cause us to connect to ourselves as a "peer",
	// double-counting the local node as ENABLED on both entries. Use the
	// stable wsrep_node_name identifier as the authoritative self-check.
	localNodeName, err := getWsrepNodeName(Connection)
	if err != nil {
		log.Debug().Err(err).Msg("CheckEventScheduler: could not query local wsrep_node_name")
	}

	nodeEvents := map[string]map[string]string{localAddr: localEvents}
	var unreachable []string

	for _, addr := range discoverPeerAddresses() {
		peerDb, err := connectToPeer(addr)
		if err != nil {
			log.Debug().Err(err).Str("peer", addr).Msg("CheckEventScheduler: could not connect to Galera peer")
			unreachable = append(unreachable, fmt.Sprintf("%s (%v)", addr, err))
			continue
		}
		if localNodeName != "" {
			if peerNodeName, err := getWsrepNodeName(peerDb); err == nil && peerNodeName == localNodeName {
				peerDb.Close()
				continue // this "peer" is actually us, reached via a different address
			}
		}
		events, err := queryEventStatuses(peerDb)
		peerDb.Close()
		if err != nil {
			log.Debug().Err(err).Str("peer", addr).Msg("CheckEventScheduler: could not query events on Galera peer")
			unreachable = append(unreachable, fmt.Sprintf("%s (%v)", addr, err))
			continue
		}
		nodeEvents[addr] = events
	}

	healthData.ClusterInfo.EventScheduler.UnreachablePeers = unreachable

	// Without every peer's event list the cross-node verdict is meaningless
	// (an event ENABLED only on the missing peer looks "ENABLED nowhere"), so
	// only notify that this node cannot reach its peers and leave the
	// consistency alarm/issue untouched until a complete check is possible.
	if len(unreachable) > 0 {
		self := common.Config.Identifier
		if localNodeName != "" {
			self = fmt.Sprintf("%s (%s)", self, localNodeName)
		}
		healthData.ClusterInfo.EventScheduler.Checked = true
		healthData.ClusterInfo.EventScheduler.NodesChecked = len(nodeEvents)
		healthData.ClusterInfo.EventScheduler.OK = false
		common.AlarmCheckDown("event scheduler peer", fmt.Sprintf("%s cannot reach Galera peer(s) for event scheduler check: %s", self, strings.Join(unreachable, "; ")), false, "", "")
		return
	}
	common.AlarmCheckUp("event scheduler peer", "All Galera peers are reachable for event scheduler check", false)

	// Union of all event keys seen across nodes.
	allKeys := make(map[string]bool)
	for _, em := range nodeEvents {
		for k := range em {
			allKeys[k] = true
		}
	}

	var noneEnabled []string
	var multiEnabled []string
	for key := range allKeys {
		if isEventExcluded(key) {
			continue
		}
		var enabledNodes []string
		for addr, em := range nodeEvents {
			if em[key] == "ENABLED" {
				enabledNodes = append(enabledNodes, addr)
			}
		}
		switch len(enabledNodes) {
		case 0:
			noneEnabled = append(noneEnabled, key)
		case 1:
			// OK
		default:
			multiEnabled = append(multiEnabled, fmt.Sprintf("%s (enabled on: %s)", key, strings.Join(enabledNodes, ", ")))
		}
	}

	// Update health data
	healthData.ClusterInfo.EventScheduler.Checked = true
	healthData.ClusterInfo.EventScheduler.NodesChecked = len(nodeEvents)
	healthData.ClusterInfo.EventScheduler.TotalEvents = len(allKeys)
	healthData.ClusterInfo.EventScheduler.NoneEnabledEvents = noneEnabled
	healthData.ClusterInfo.EventScheduler.MultiEnabledEvents = multiEnabled
	healthData.ClusterInfo.EventScheduler.OK = len(noneEnabled) == 0 && len(multiEnabled) == 0

	if len(noneEnabled) > 0 || len(multiEnabled) > 0 {
		var details []string
		if len(noneEnabled) > 0 {
			details = append(details, fmt.Sprintf("no node has ENABLED for: %s", strings.Join(noneEnabled, ", ")))
		}
		if len(multiEnabled) > 0 {
			details = append(details, fmt.Sprintf("multiple nodes have ENABLED for: %s", strings.Join(multiEnabled, "; ")))
		}
		msg := "Galera event scheduler inconsistency detected: " + strings.Join(details, " | ")
		msgTr := "Galera event scheduler tutarsızlığı tespit edildi: " + strings.Join(details, " | ")
		subject := fmt.Sprintf("%s için Galera Event Scheduler Tutarsızlığı", common.Config.Identifier)

		common.AlarmCheckDown("event scheduler", msg, false, "", "")
		issues.CheckDown("event-scheduler", subject, msgTr, false, 0)
	} else {
		common.AlarmCheckUp("event scheduler", "Event scheduler ENABLE/SLAVESIDE_DISABLED consistent across cluster", false)
		issues.CheckUp("event-scheduler", "Event scheduler durumu küme genelinde tutarlı")
	}
}
