FROM alpine:3.22
ARG GREETING=world
# A workload with sbx@1 needs bash and an image user. The other packages
# are the tools of this kit.
RUN apk add --no-cache bash ca-certificates curl git \
 && adduser -D -u 1000 -s /bin/bash agent \
 && echo "hello ${GREETING}" > /etc/motd
USER agent
WORKDIR /home/agent
ENTRYPOINT ["bash"]
CMD ["-l"]
