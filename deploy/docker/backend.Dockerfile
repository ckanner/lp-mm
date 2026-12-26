FROM gcr.io/distroless/static-debian13:nonroot@sha256:8ce6dd87e9823c5b48dcfb2c8604714ccb351ce59607327bcc4957448da279b5
COPY --chmod=0555 lpmm /lpmm
# What shows the documents of customers. Empty on arm64.
COPY --chmod=0555 page /page
USER 65532:65532
ENTRYPOINT ["/lpmm", "--runtime", "/srv/lpmm", "--database-file", "/srv/lpmm/db"]
