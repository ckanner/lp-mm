FROM node:26.15.0-alpine3.25@sha256:86e5f875d14818ce8131f24a3e8936c20694140045b8f03b645e60534852424e AS node

FROM scratch AS site
COPY --from=node /usr/local/bin/node /usr/local/bin/node
COPY --from=node /lib/ld-musl-*.so.1 /lib/
# amd64 Node additionally links libatomic. Retain the SONAME and its target.
COPY --from=node /usr/lib/libgcc_s.so.1 /usr/lib/libstdc++.so.6* /usr/lib/libatomic.so.1* /usr/lib/
WORKDIR /app
COPY site.mjs site.json index.html ./
COPY assets/ ./assets/
USER 65532:65532

FROM site AS platform
ENTRYPOINT ["/usr/local/bin/node", "/app/site.mjs", "platform"]

FROM site AS ops
ENTRYPOINT ["/usr/local/bin/node", "/app/site.mjs", "ops"]

FROM site AS wallet
ENTRYPOINT ["/usr/local/bin/node", "/app/site.mjs", "wallet"]
