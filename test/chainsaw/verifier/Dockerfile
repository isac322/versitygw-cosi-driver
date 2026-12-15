FROM amazon/aws-cli:latest
# The CLI needs explicit path-style configuration; the Secret's
# AWS_S3_ADDRESSING_STYLE variable is not an AWS CLI setting.
RUN yum install -y jq && yum clean all \
    && printf '[default]\ns3 =\n    addressing_style = path\n' > /etc/aws-cli-config
ENV AWS_CONFIG_FILE=/etc/aws-cli-config \
    AWS_EC2_METADATA_DISABLED=true \
    AWS_PAGER=""
COPY entrypoint.sh /usr/local/bin/entrypoint.sh
COPY admin.sh /usr/local/bin/admin.sh
RUN chmod +x /usr/local/bin/entrypoint.sh /usr/local/bin/admin.sh
# Default entrypoint is user-mode; admin Jobs override to /usr/local/bin/admin.sh.
ENTRYPOINT ["/usr/local/bin/entrypoint.sh"]
