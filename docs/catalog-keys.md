# Catalog signing keys

The signed catalog ([signed-catalog.md](signed-catalog.md)) has five TUF
roles. This page says where each key lives, why, and the exact steps on
macOS to make them, use them, renew them and recover from a loss. It
replaces the earlier plan of key files on USB drives used from a clean
offline boot.

## The keys

| Key | Role | Where it lives | What protects it |
| --- | --- | --- | --- |
| **A** | root | YubiKey, PIV slot 9c, generated on the device | cannot be copied off; PIN and a touch for every signature |
| **B** | root | encrypted key file, in a Dashlane secure note | a passphrase that is memorised and never stored in Dashlane |
| **C** | root | encrypted key file, printed as a QR code on paper (2 copies) | a passphrase handwritten on a card, kept apart from the QR |
| targets | targets | hobkeep/data, `targets` environment secret | every use waits for the maintainer's approval in GitHub |
| snapshot, timestamp | snapshot, timestamp | hobkeep/data, `signing` environment secret | only `main` can use it; can't publish a catalog on its own |

Any **2 of the 3 root keys** sign a root. Day to day that is A and B. C is
the backup and is only touched if A or B is lost.

The YubiKey key is Ed25519 when the firmware is 5.7 or later, and ECDSA
P-256 otherwise. Both are verified by go-tuf and so by every hobkeep
client. `hobkeep-publish` accepts these two types and refuses all others.

### What this protects against

| If this happens | The attacker gets | Root keys | Result |
| --- | --- | --- | --- |
| Dashlane account taken over | B's ciphertext, no passphrase | 0 | safe; rotate B anyway |
| Mac malware while you sign | B (passphrase typed, file open); one YubiKey signature per touch | 1 | can't sign a root alone; rotate B |
| Burglary at home | C's QR and its passphrase card, the YubiKey if it is home (no PIN) | 1 | rotate C (and A if taken) |
| Burglary **and** Dashlane taken over | C, B's ciphertext only | 1 | B's passphrase is only in your head |
| GitHub account taken over | can approve a targets signing | 0 | can ship a bad catalog until you rotate targets; see below |

| If this is lost | Keys left | Recovery |
| --- | --- | --- |
| YubiKey (or its PIN blocked) | B + C | `next-root` with B and C, adding a new YubiKey key |
| B's passphrase forgotten, or Dashlane account | A + C | `next-root` with A and C, adding a new key file |
| Paper (QR or passphrase card) | A + B | `next-root` with A and B, adding a new paper key |
| Two of the three | 1 | no recovery: a new hobkeep release with a new root (below) |

Accepted trade-offs, against the earlier offline-boot plan:

- **Keys are made and used on an everyday, online Mac.** Malware there at
  the moment of signing can learn B and get one YubiKey signature for
  something else. It still needs a second key for a root, and every root
  goes through a pull request that you read on github.com and that CI
  checks before publishing.
- **The targets key is online**, in a GitHub environment that needs your
  approval. A stolen GitHub session could approve a bad catalog. A catalog
  is data, checked by hobkeep's strict parser, and every model file in it is
  pinned by SHA-256 to an allowlisted source, but a bad catalog could still
  point at a malicious file from an allowlisted host. So: a hardware key
  (the same YubiKey works, as a passkey) as GitHub's second factor, and a
  look at the catalog diff before you approve.

## What you need

- The YubiKey: a YubiKey 5. `ykman info` shows its firmware.
- On the Mac, from Homebrew: `brew install ykman qrencode zbar go gh`.
  `go version` must be at least the `go` line in hobkeep's `go.mod`, and
  Xcode's command-line tools must be installed (`xcode-select --install`):
  YubiKey support needs cgo.
- `gh auth login` as the maintainer, with admin rights on hobkeep/data.
- A printer, ideally on USB. Only ciphertext gets printed, but don't
  print from a shared office printer.
- About an hour, uninterrupted.

## 1. Workspace: a RAM disk

Every file of the ceremony lives on a RAM disk: never written to the SSD,
not in Time Machine, not synced by iCloud, gone when it is ejected.

```sh
DEV=$(hdiutil attach -nomount ram://1048576)   # 512 MiB
diskutil erasevolume APFS hkkeys "$DEV"
sudo mdutil -i off /Volumes/hkkeys             # no Spotlight index
cd /Volumes/hkkeys && umask 077
```

## 2. Build hobkeep-publish with YubiKey support

Release binaries are built without cgo, so they cannot talk to a YubiKey.
Build it from `main`, at a commit you have checked on GitHub:

```sh
git clone https://github.com/hobkeep/hobkeep src
git -C src log -1 --format='%H %G? %s'          # compare with GitHub; %G? should be G
(cd src && go build -tags yubikey -trimpath -o ../hobkeep-publish ./cmd/hobkeep-publish)
./hobkeep-publish 2>&1 | head -1
```

## 3. The YubiKey (key A)

Only the PIV application is used. It is separate from the YubiKey's
FIDO2 passkeys, OTP and OpenPGP, and nothing here touches those.

```sh
ykman info        # note "Firmware version"
ykman piv info    # PIV state; slot 9c should be empty
```

If PIV has been used before and you don't need what's in it,
`ykman piv reset` resets **only** PIV (your passkeys stay).

Then set the PIV access codes:

```sh
ykman piv access change-pin            # default PIN 123456. Pick 6-8 characters and memorise it
ykman piv access change-puk            # default PUK 12345678. Type something random and don't keep it
ykman piv access change-management-key --generate --protect   # Enter for the default key
```

- **PIN:** 3 wrong tries block it.
- **No PUK on purpose:** a PUK can reset a blocked PIN, so anyone holding
  both it and the YubiKey would have key A. Without one, a blocked PIN
  just means A is lost, and B and C replace it.
- **Management key:** this is only needed to generate keys. `--protect`
  keeps it on the YubiKey behind the PIN.

Generate the key, on the device, with a PIN and a touch for every
signature. Use `ED25519` on firmware 5.7 or later, and `ECCP256` before
that:

```sh
ykman piv keys generate -a ED25519 --pin-policy ALWAYS --touch-policy ALWAYS 9c root-a.ykman.pub
```

Check it, and save its attestation: certificates, signed by Yubico's CA,
that prove the key was generated on this YubiKey and can't be exported,
with these policies:

```sh
mkdir attest
./hobkeep-publish pubkey -attest attest yubikey:9c root-a.pub
cmp root-a.ykman.pub root-a.pub && echo same key
```

`pubkey` refuses a key that was imported (it can't be attested), and one
without touch ALWAYS or PIN ALWAYS. It prints the serial, the firmware
and the TUF key ID. Write the key ID down next to the other two.

If it says the card is busy, quit whatever holds it (`gpgconf --kill
scdaemon`, Yubico Authenticator).

## 4. The Dashlane key (key B)

Choose its passphrase: six or more random words (about 77 bits, or more),
for example from the EFF large wordlist and real dice. Memorise it, and
type it a few times today and again next week. It is never written down
and never goes into Dashlane. It is only ever typed into
`hobkeep-publish`'s prompt.

```sh
./hobkeep-publish keygen -encrypt root-b.pem         # asks the passphrase twice
./hobkeep-publish pubkey root-b.pem root-b.check.pub # asks again: proves you can type it
cmp root-b.pem.pub root-b.check.pub && echo ok
pbcopy < root-b.pem
```

In Dashlane, add a **Secure Note** titled `hobkeep catalog root key B
(encrypted)`. Paste the clipboard, and add a line with B's key ID. Then
copy the note's text back and check it round-trips:

```sh
pbpaste > root-b.restored.pem && cmp root-b.pem root-b.restored.pem && echo ok
```

The clipboard only ever holds ciphertext, which is protected by scrypt
(N=2^17) and the passphrase.

## 5. The paper key (key C)

```sh
./hobkeep-publish keygen -encrypt root-c.pem         # its own passphrase (see below)
qrencode -l M -s 8 -o root-c.png -r root-c.pem
zbarimg --raw -q root-c.png > root-c.scanned.pem
./hobkeep-publish pubkey root-c.scanned.pem root-c.check.pub   # decrypts what the QR holds
cmp root-c.pem.pub root-c.check.pub && echo ok
(echo "hobkeep catalog root key C (encrypted). Restore: docs/catalog-keys.md"; echo; cat root-c.pem) > root-c.txt
```

Print **two copies** of each, `root-c.png` from Preview and `root-c.txt`
with `lp -n 2 root-c.txt`, and write C's key ID and the date on them by
hand. The text is a fallback if a QR code can't be read. It is about 490
bytes of base64, so it can be typed back in. Then:

- Keep one copy at home, in a folder or a safe, and the other somewhere
  else: an office drawer, or with family. They are ciphertext, so a copy
  away from home costs little.
- Write **C's passphrase** by hand on a separate card. Keep it at home,
  but not with the QR sheet. It is never stored on a computer.

## 6. Targets, snapshot and timestamp keys

These are plain key files, and they go straight into GitHub secrets.

```sh
./hobkeep-publish keygen targets.pem
./hobkeep-publish keygen snapshot.pem
./hobkeep-publish keygen timestamp.pem
```

Next, set up the two environments of hobkeep/data. Each is pinned to
`main`. `targets` waits for your approval on every run (`7076088` is the
maintainer's GitHub user ID: `gh api user --jq .id`). Self-review stays
allowed, because you approve your own merges.

```sh
for env in targets signing; do
  if [ "$env" = targets ]; then rev='[{"type":"User","id":7076088}]'; else rev='[]'; fi
  gh api -X PUT "repos/hobkeep/data/environments/$env" --input - <<EOF
{"wait_timer":0,"prevent_self_review":false,"reviewers":$rev,
 "deployment_branch_policy":{"protected_branches":false,"custom_branch_policies":true}}
EOF
  gh api -X POST "repos/hobkeep/data/environments/$env/deployment-branch-policies" \
    -f name=main -f type=branch 2>/dev/null || true
done

gh secret set TUF_TARGETS_KEY   --env targets --repo hobkeep/data < targets.pem
gh secret set TUF_SNAPSHOT_KEY  --env signing --repo hobkeep/data < snapshot.pem
gh secret set TUF_TIMESTAMP_KEY --env signing --repo hobkeep/data < timestamp.pem
```

`gh secret set` encrypts on the Mac, to the repository's public key. No
other copy of these three keys survives the RAM disk. If one is lost or
leaks, a new root replaces it (step 11).

## 7. Sign the first root

```sh
./hobkeep-publish init-root -dir site \
  -root-key yubikey:9c -root-key root-b.pem -root-pub root-c.pem.pub -threshold 2 \
  -targets-pub targets.pem.pub -snapshot-pub snapshot.pem.pub -timestamp-pub timestamp.pem.pub
```

It prints the plan first: every key ID and type, the threshold and the
expiry. Check the three root IDs against the ones you wrote down. Then
it asks for B's passphrase and the YubiKey PIN, and you touch the YubiKey
once. It checks that the result verifies, threshold included, before it
writes `site/metadata/1.root.json`.

## 8. Publish it (hobkeep/data pull request)

```sh
git clone https://github.com/hobkeep/data data && cd data
git switch -c real-root
mkdir -p root keys
cp ../site/metadata/1.root.json root/
cp ../root-a.pub ../root-b.pem.pub ../root-c.pem.pub ../targets.pem.pub \
   ../snapshot.pem.pub ../timestamp.pem.pub keys/
cp ../attest/*.pem keys/
shasum -a 256 root/1.root.json
git add root keys && git commit -S -m "Real root: YubiKey + key file + paper, 2 of 3"
git push -u origin real-root
```

Open the pull request, and paste into it what `init-root` printed and the
SHA-256. Public keys and attestation certificates are safe to publish,
and anyone can check the YubiKey's attestation:

```sh
openssl verify -partial_chain -CAfile keys/yubikey-*-9c.device.pem keys/yubikey-*-9c.attestation.pem
```

(`hobkeep-publish pubkey` also checks the device certificate up to
Yubico's root CA. Yubico publishes that CA on its PIV attestation page.)

Merge it. The **sign** run that the merge starts stops with "a different
version 1 root is published: run sign with reset". That is expected. Then
run **sign** once by hand with *reset* ticked (Actions →
sign → Run workflow → reset) and approve it. This one-time step replaces
the test-key repository on `pages` with the new root, then signs and
publishes the catalog. The test-key history stays in `pages`' history.

## 9. Embed the root in hobkeep

In hobkeep, a pull request replaces `internal/bundle/root.json` with
hobkeep/data's `root/1.root.json`, byte for byte. Check the SHA-256 against
the one in the data pull request. From that release on, installs trust the
real root.

## 10. Clean up

```sh
cd / && hdiutil detach /Volumes/hkkeys
```

Dashlane has B, the paper has C, the YubiKey has A, and GitHub has the rest.

## Day to day: a catalog change

1. Open a pull request in hobkeep/data that changes `catalog.json`, and merge it.
2. **sign** starts and waits. GitHub emails you. Open the run, read the
   catalog diff it shows, and approve.
3. It signs the targets, then publishes the snapshot and timestamp.
   Nothing to type, no keys.

The targets metadata expires after 3 months. On the 1st of each month,
**sign** checks it. If it expires within 45 days, it re-signs the same
catalog, and that waits for your approval too. **refresh** re-signs the
timestamp daily, and it fails, so GitHub emails you, if the targets
expire within 21 days or the root within 60.

## Yearly: renew the root

The root expires a year after it was signed, and **refresh** warns 60
days before. On a RAM disk (step 1), with the build from step 2:

```sh
git clone --branch pages https://github.com/hobkeep/data site   # the published repository
git clone https://github.com/hobkeep/data data                  # for the pull request
pbpaste > root-b.pem        # B: copy the Dashlane note first
./hobkeep-publish next-root -dir site -root-key yubikey:9c -root-key root-b.pem
cp site/metadata/2.root.json data/root/   # the version it printed
```

Then commit that file on a branch of `data`, open a pull request, and
merge it. **sign** checks
that it is signed by 2 of the current root's keys and 2 of its own, then
publishes it.

## Recovery and rotation

All of these are `next-root`, followed by the same pull request. Every
root needs 2 of the current root's keys and 2 of the new one's.
`next-root` prints the plan before anything is signed.

- **YubiKey lost, broken or PIN blocked:** set up the new YubiKey as in
  step 3, giving you `root-a2.pub`. Then sign with B and C (C from the
  QR: `zbarimg --raw -q scan.png > root-c.pem`, or type it back in from the
  text):

  ```sh
  ./hobkeep-publish next-root -dir site -remove <A's key ID> -add-pub root-a2.pub \
    -root-key root-b.pem -root-key root-c.pem
  ```

- **B's passphrase forgotten, or Dashlane lost:** make B2 as in step 4,
  then sign with A and C, using `-remove <B's ID> -add-pub root-b2.pem.pub`.
- **Paper lost, or its card seen:** make C2 as in step 5, then sign with
  A and B, using `-remove <C's ID> -add-pub root-c2.pem.pub`.
  Destroy the old copies you still have.
- **Targets, snapshot or timestamp key leaked or lost:** make a new one
  (step 6), sign with A and B using `-targets-pub new.pem.pub` (or
  `-snapshot-pub`, `-timestamp-pub`), and replace the secret. Treat any
  catalog signed after a targets leak as untrusted, and publish a fixed
  catalog straight after the new root.
- **Two root keys lost or compromised:** installed clients can't be
  moved on safely. Publish a hobkeep release with a new embedded root, and
  announce it in a security advisory.

Rotate B and C every few years anyway, and whenever in doubt: a
rotation costs one `next-root`.

## Later: two YubiKeys

Buying a second YubiKey later doesn't need any of this redone. Set it up
as in step 3, then run `next-root` with A and B and `-add-pub`. At that
point a 2-of-4 root, or a move of B off Dashlane, is one more `next-root`.
