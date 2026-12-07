FROM caddy:2.9.1-alpine
RUN apk add --no-cache jq
COPY start.sh /usr/local/bin/uptech-caddy
ENTRYPOINT ["/bin/sh", "/usr/local/bin/uptech-caddy"]
CMD ["caddy", "run", "--resume", "--config", "/etc/caddy/caddy.json"]
