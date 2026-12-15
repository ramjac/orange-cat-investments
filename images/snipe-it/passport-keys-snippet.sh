# OCI patch (7.55): the oci-internal deployment mounts no volume at
# /var/lib/snipeit, so Passport OAuth keys vanish on every pod restart while
# the storage symlinks baked into the image dangle; every API request then
# fails with "Invalid key supplied" (league/oauth2-server CryptKey).
# Regenerate the keypair when absent. Personal access tokens are stored
# hashed in the database and remain valid across regeneration.
if [ ! -f /var/lib/snipeit/keys/oauth-private.key ] || [ ! -f /var/lib/snipeit/keys/oauth-public.key ]; then
  echo "Generating Passport OAuth keys..."
  (cd /var/www/html && php artisan passport:keys --force)
  chown docker:root /var/lib/snipeit/keys/oauth-public.key /var/lib/snipeit/keys/oauth-private.key
  chmod 660 /var/lib/snipeit/keys/oauth-public.key
  chmod 600 /var/lib/snipeit/keys/oauth-private.key
fi
