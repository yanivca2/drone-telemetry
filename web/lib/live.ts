/** A log line as the server streams it (stream "logs"). */
export type LogLine = {
  drone_id: string;
  boot_id: string;
  seq: number;
  source: string;
  level: string;
  timestamp: string;
  error_code: number;
  flow_id: number;
  message: string;
  location?: { lat: number; lon: number };
  firmware_ver?: string;
};

/** A telemetry frame as the server streams it (stream "telemetry"). */
export type TelemetryFrame = {
  drone_id: string;
  boot_id: string;
  seq: number;
  timestamp: string;
  location: { lat: number; lon: number };
  battery_pct: number;
  signal_dbm: number;
  motor_temp_c: number;
  status: string;
};
