#!/bin/bash
curl -fLO https://github.com/vmindtech/vke-agent/releases/download/v{{.vkeAgentVersion}}/vke-agent_v{{.vkeAgentVersion}}_linux_amd64.tar.gz
systemctl stop ufw
systemctl disable ufw
tar -xvf vke-agent_v{{.vkeAgentVersion}}_linux_amd64.tar.gz
chmod +x vke-agent
./vke-agent --vkeAPIEndpoint={{.vkeAPIEndpoint}} --bootstrapToken={{.bootstrapToken}}