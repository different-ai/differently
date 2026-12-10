#!/bin/sh
install -d -m 0755 /etc/ssh/sshd_config.d
printf '%s\n' 'GatewayPorts clientspecified' > /etc/ssh/sshd_config.d/70-differently-demo.conf
systemctl reload ssh
