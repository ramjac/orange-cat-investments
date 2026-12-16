# Snipe-IT with the PostgreSQL driver (OCI infra image, Phase 13 / 7.55).
#
# The upstream snipe/snipe-it:latest image (Ubuntu 26.04, PHP 8.5) ships the
# MySQL PDO drivers only, while the oci-internal deployment targets
# postgres-internal (DB_CONNECTION=pgsql). Without pdo_pgsql every request
# fails with "could not find driver", the installer never completes, and the
# app is effectively down. This derived image installs the missing
# php8.5-pgsql extension and patches two upstream gaps (below).
#
# Rebuild and push (requires buildah and access to the in-cluster Harbor
# registry; run from the repository root):
#   buildah bud -f images/snipe-it/Dockerfile -t localhost:32000/snipe-it:pgsql images/
#   buildah push --tls-verify=false localhost:32000/snipe-it:pgsql \
#     docker://192.168.1.246:32000/snipe-it:pgsql
FROM snipe/snipe-it:latest
USER root
# A rootless buildah cannot map the _apt sandbox user/GID, so apt's HTTP
# method dies with setgroups/seteuid failures. Run the method as root for
# this build-only step and drop the override afterwards.
RUN printf 'APT::Sandbox::User "root";\n' > /etc/apt/apt.conf.d/20rootless-build \
    && apt-get update \
    && (apt-get install -y --no-install-recommends php8.5-pgsql \
        || apt-get install -y --no-install-recommends php-pgsql) \
    && rm -rf /var/lib/apt/lists/* /etc/apt/apt.conf.d/20rootless-build

# Upstream bug: the Asset model declares `unique_undeleted:assets,asset_tag`,
# and the rule closure feeds $parameters[1] straight into
# `where('id', '!=', ...)`. The UniqueUndeletedTrait rewrite (field name ->
# numeric row id) only runs on the model save path, so REST API asset
# creation (StoreAssetRequest validates the raw model rules) casts the string
# 'asset_tag' to integer and every POST /api/v1/hardware dies with HTTP 500
# ("invalid input syntax for type integer"). Coerce a non-numeric id
# parameter to 0 (correct "new row" semantics); numeric ids from the web
# path are untouched. The grep guard fails the build if upstream changes the
# line so the patch can never silently rot.
RUN sed -i "s/->where('id', '!=', \$parameters\[1\])->count();/->where('id', '!=', is_numeric(\$parameters[1] ?? null) ? (int) \$parameters[1] : 0)->count();/" \
        /var/www/html/app/Providers/ValidationServiceProvider.php \
    && grep -q "is_numeric(\$parameters\[1\] ?? null)" /var/www/html/app/Providers/ValidationServiceProvider.php \
    && php -l /var/www/html/app/Providers/ValidationServiceProvider.php

# Second OCI patch: upstream never generates the Passport OAuth keypair; it
# expects /var/lib/snipeit/keys to arrive on a mounted volume. On a fresh pod
# the storage/oauth-*.key symlinks dangle and every API request fails with
# "Invalid key supplied" (league/oauth2-server CryptKey) until someone runs
# passport:keys by hand. Inject first-boot generation into startup.sh; with
# the snipe-it-data-pvc volume the keypair persists across restarts, keeping
# minted API tokens valid. The guards fail the build if the anchor line
# disappears or the result is not valid shell.
COPY snipe-it/passport-keys-snippet.sh /tmp/passport-keys-snippet.sh
RUN sed -i '\|^chown -R docker:root /var/lib/snipeit/keys$|r /tmp/passport-keys-snippet.sh' \
        /startup.sh \
    && grep -q "passport:keys --force" /startup.sh \
    && bash -n /startup.sh \
    && rm /tmp/passport-keys-snippet.sh