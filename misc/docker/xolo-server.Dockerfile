FROM alpine:3.23 AS runtime

RUN apk add \
    ca-certificates \
    openssl \
    gcompat \
    tzdata \
  && update-ca-certificates

COPY xolo-server /usr/local/bin/xolo-server
COPY xolo-migrate /usr/local/bin/xolo-migrate
COPY xolo-adoption /usr/local/bin/xolo-adoption

RUN mkdir -p /plugins
COPY xolo-plugin-time-restriction /plugins/time-restriction
COPY xolo-plugin-dummy-model /plugins/dummy-model
COPY xolo-plugin-fuzzy-evaluator /plugins/fuzzy-evaluator
COPY xolo-plugin-request-inspector /plugins/request-inspector
COPY xolo-plugin-complexity-scorer /plugins/complexity-scorer
COPY xolo-plugin-text-classifier /plugins/text-classifier
COPY xolo-plugin-prompt-guard /plugins/prompt-guard
COPY xolo-plugin-llm-classifier /plugins/llm-classifier
COPY xolo-plugin-energy-estimator /plugins/energy-estimator
COPY xolo-plugin-budget-pressure /plugins/budget-pressure
COPY xolo-plugin-script-processor /plugins/script-processor
COPY xolo-plugin-pseudonymizer /plugins/pseudonymizer
COPY xolo-plugin-mcp-bridge /plugins/mcp-bridge
COPY xolo-plugin-system-prompt /plugins/system-prompt

ENV XOLO_STORAGE_DATABASE_DSN=/data/data.sqlite
# /plugins.d receives external plugins (a volume or a derived image); the
# built-in plugins of /plugins win on a name clash.
RUN mkdir -p /plugins.d
ENV XOLO_PLUGINS_DIR=/plugins:/plugins.d

VOLUME /data
VOLUME /root/.cache/go-anon

EXPOSE 3002

CMD ["/usr/local/bin/xolo-server"]
