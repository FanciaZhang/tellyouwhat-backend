#!/usr/bin/env bash
set -euo pipefail

backend_dir=/opt/tellyouwhat/backend
deploy_user=$(stat -c '%U' "$backend_dir")
test "$deploy_user" != root
id "$deploy_user" >/dev/null
# A registered blue/green deployment selects its own private environment at
# each run. Do not copy the retired root environment into the service.
if [[ -f "$backend_dir/.operations/blue-green.json" ]]; then
  operation_config='Environment=TELLYOUWHAT_REQUIRE_ACTIVE_SLOT=1'
else
  test -f "$backend_dir/.env.production"
  operation_config="LoadCredential=production-env:$backend_dir/.env.production
Environment=TELLYOUWHAT_ENV_FILE=%d/production-env"
fi
test -f "$backend_dir/deploy/tencent/operations.py"
unit_dir=$(mktemp -d)
trap 'rm -rf "$unit_dir"' EXIT

cat > "$unit_dir/tellyouwhat-operation@.service" <<EOF
[Unit]
Description=TellYouWhat backend %i
Requires=docker.service
After=docker.service network-online.target
Wants=network-online.target

[Service]
Type=oneshot
User=$deploy_user
WorkingDirectory=$backend_dir
$operation_config
PrivateMounts=true
ExecStart=/usr/bin/python3 $backend_dir/deploy/tencent/operations.py %i
TimeoutStartSec=40min
UMask=0077
Nice=10
IOSchedulingClass=best-effort
IOSchedulingPriority=7
EOF

make_timer() {
  local operation="$1" calendar="$2"
  cat > "$unit_dir/tellyouwhat-$operation.timer" <<EOF
[Unit]
Description=Scheduled TellYouWhat $operation

[Timer]
OnCalendar=$calendar
Persistent=true
RandomizedDelaySec=120
Unit=tellyouwhat-operation@$operation.service

[Install]
WantedBy=timers.target
EOF
}
make_timer maintenance '*-*-* 03:25:00 Asia/Shanghai'
cat > "$unit_dir/tellyouwhat-health.timer" <<EOF
[Unit]
Description=Continuous TellYouWhat health monitoring

[Timer]
OnBootSec=30s
OnUnitActiveSec=60s
AccuracySec=5s
Unit=tellyouwhat-operation@health.service

[Install]
WantedBy=timers.target
EOF
cat > "$unit_dir/tellyouwhat-deployment.service" <<EOF
[Unit]
Description=TellYouWhat active slot recovery and draining
Requires=docker.service
After=docker.service network-online.target caddy.service
Wants=network-online.target

[Service]
Type=oneshot
User=$deploy_user
WorkingDirectory=$backend_dir
ExecStart=/usr/bin/python3 $backend_dir/deploy/tencent/release.py maintain
TimeoutStartSec=150s
UMask=0077
EOF
cat > "$unit_dir/tellyouwhat-deployment.timer" <<EOF
[Unit]
Description=Reconcile TellYouWhat release slots

[Timer]
OnBootSec=10s
OnUnitActiveSec=15s
AccuracySec=1s
Unit=tellyouwhat-deployment.service

[Install]
WantedBy=timers.target
EOF
# Only replace our units on drift. Do not touch archived backup material.
dropin=/etc/systemd/system/tellyouwhat-operation@maintenance.service.d
cat > "$unit_dir/retry.conf" <<EOF
[Unit]
StartLimitIntervalSec=1h
StartLimitBurst=3

[Service]
Restart=on-failure
RestartSec=2min
EOF
timers=(tellyouwhat-maintenance.timer tellyouwhat-health.timer tellyouwhat-deployment.timer)
for old in tellyouwhat-backup.timer tellyouwhat-restore.timer; do
  if systemctl is-enabled --quiet "$old" || systemctl is-active --quiet "$old"; then
    sudo -n systemctl disable --now "$old"
  fi
  if systemctl is-enabled --quiet "$old" || systemctl is-active --quiet "$old"; then
    echo "Failed to retire $old" >&2
    exit 1
  fi
done
changed=false
for unit in "$unit_dir"/*.service "$unit_dir"/*.timer; do
  cmp -s "$unit" "/etc/systemd/system/${unit##*/}" || changed=true
done
cmp -s "$unit_dir/retry.conf" "$dropin/retry.conf" || changed=true
if "$changed"; then
  sudo -n systemd-analyze verify "$unit_dir"/*.service "$unit_dir"/*.timer
  sudo -n install -m 644 "$unit_dir"/*.service "$unit_dir"/*.timer /etc/systemd/system/
  sudo -n install -d -m 755 "$dropin"
  sudo -n install -m 644 "$unit_dir/retry.conf" "$dropin/retry.conf"
  sudo -n systemctl daemon-reload
  echo 'Updated managed service definitions'
fi
for timer in "${timers[@]}"; do
  if ! systemctl is-enabled --quiet "$timer" || ! systemctl is-active --quiet "$timer"; then
    sudo -n systemctl enable --now "$timer"
  fi
  systemctl is-enabled --quiet "$timer" && systemctl is-active --quiet "$timer" || exit 1
done
echo 'Managed timers verified'
