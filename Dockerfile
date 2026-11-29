# Built by GoReleaser (dockers_v2): the binaries are already in the context,
# one directory per platform. Nothing is compiled here.
FROM gcr.io/distroless/static-debian12:nonroot
ARG TARGETPLATFORM
COPY $TARGETPLATFORM/ambermoth /usr/local/bin/ambermoth
USER 65532:65532
# Created after USER so the volume starts out owned by the proxy's user.
WORKDIR /data
ENV AMBERMOTH_DIR=/data
VOLUME /data
EXPOSE 8787
ENTRYPOINT ["/usr/local/bin/ambermoth"]
# The proxy has to listen on all addresses inside the container for a published port to reach it.
CMD ["proxy", "-listen", "0.0.0.0:8787"]
