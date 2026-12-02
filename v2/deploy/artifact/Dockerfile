# Artifact-only build context: verified zalgpsd from an exact successful CI run.
FROM scratch
COPY --chown=65532:65532 --chmod=0555 zalgpsd /zalgpsd
USER 65532:65532
EXPOSE 18082
HEALTHCHECK --interval=30s --timeout=3s --start-period=20s --retries=3 CMD ["/zalgpsd", "probe-ready"]
ENTRYPOINT ["/zalgpsd"]
CMD ["serve"]
