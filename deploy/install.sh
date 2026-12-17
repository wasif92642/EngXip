#!/usr/bin/env bash
# Install a built binary as a systemd service. Run "make build" first.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ $EUID -eq 0 ]] || { echo "run with sudo" >&2; exit 1; }
[[ -x bin/engxip ]] || { echo "bin/engxip not found: run 'make build'" >&2; exit 1; }

id engxip &>/dev/null || useradd --system --no-create-home --shell /usr/sbin/nologin engxip
install -m 755 bin/engxip /usr/local/bin/engxip
install -d -m 755 /etc/engxip /usr/local/share/doc/engxip
install -m 644 docs/*.md /usr/local/share/doc/engxip/
# Never overwrite settings an administrator has edited.
if [[ ! -f /etc/engxip/engxip.yaml ]]; then
  sed 's|^data_dir: data$|data_dir: /var/lib/engxip|' engxip.example.yaml > /etc/engxip/engxip.yaml
  chown root:engxip /etc/engxip/engxip.yaml
  chmod 640 /etc/engxip/engxip.yaml
fi
install -m 644 deploy/engxip.service /etc/systemd/system/engxip.service
systemctl daemon-reload
systemctl enable engxip
systemctl restart engxip
echo "Installed. API key: sudo cat /var/lib/engxip/api_key"
