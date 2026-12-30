#!/usr/bin/env bash
# @@License : MIT
# shellcheck source=tests/lib.sh
set -eo pipefail

source "$(dirname -- "${BASH_SOURCE[0]}")/lib.sh"

mode=${1:-all}
case ${mode} in
  systemd) modes=(systemd) ;;
  openrc) modes=(openrc) ;;
  all) modes=(systemd openrc) ;;
  *)
    printf '%s\n' 'Usage: virt.sh [systemd|openrc|all]' >&2
    exit 2
    ;;
esac
case ${VIRT_SECUREBOOT:-default} in
  default | off) ;;
  *)
    printf '%s\n' 'ERROR: VIRT_SECUREBOOT must be default or off' >&2
    exit 2
    ;;
esac

backend=${VIRT_BACKEND:-auto}
case ${backend} in
  auto | incus | libvirt | virtualbox) ;;
  *)
    printf '%s\n' 'ERROR: VIRT_BACKEND must be auto, incus, libvirt or virtualbox' >&2
    exit 2
    ;;
esac

probe_incus() {
  command -v incus >/dev/null 2>&1 || {
    printf '%s' 'incus is not installed'
    return 1
  }
  timeout 30 incus info >/dev/null 2>&1 || {
    printf '%s' 'the Incus daemon is not reachable'
    return 1
  }
  [[ -w /dev/kvm ]] || {
    printf '%s' '/dev/kvm is missing or not writable'
    return 1
  }
}
probe_libvirt() {
  command -v virsh >/dev/null 2>&1 || {
    printf '%s' 'virsh (libvirt) is not installed'
    return 1
  }
  command -v virt-install >/dev/null 2>&1 || {
    printf '%s' 'virt-install is not installed'
    return 1
  }
  timeout 30 virsh -c qemu:///system uri >/dev/null 2>&1 || {
    printf '%s' 'qemu:///system is not reachable'
    return 1
  }
}
probe_virtualbox() {
  command -v VBoxManage >/dev/null 2>&1 || {
    printf '%s' 'VBoxManage (VirtualBox) is not installed'
    return 1
  }
  local maker
  for maker in xorriso genisoimage mkisofs; do
    command -v "${maker}" >/dev/null 2>&1 && break
  done
  command -v "${maker:-missing}" >/dev/null 2>&1 || {
    printf '%s' 'xorriso, genisoimage or mkisofs is required'
    return 1
  }
  [[ $(uname -s) != Linux || -c /dev/vboxdrv ]] || {
    printf '%s' 'the vboxdrv kernel module is not loaded'
    return 1
  }
}

select_backend() {
  local requested=${VIRT_BACKEND:-auto} candidate reason report=''
  for candidate in incus libvirt virtualbox; do
    [[ ${requested} == auto || ${requested} == "${candidate}" ]] || continue
    if reason=$(probe_"${candidate}"); then
      BACKEND=${candidate}
      return
    fi
    report+="  ${candidate}: ${reason}"$'\n'
  done
  printf 'ERROR: no supported hypervisor on this host (VIRT_BACKEND=%s):\n%s' "${requested}" "${report}" >&2
  exit 69
}
select_backend

if [[ ${BACKEND} != incus ]]; then
  for init in "${modes[@]}"; do
    if [[ ${init} == systemd ]]; then image_var=VIRT_IMAGE_SYSTEMD; else image_var=VIRT_IMAGE_OPENRC; fi
    image=${!image_var:-}
    if [[ -z ${image} || ! -r ${image} ]]; then
      printf 'ERROR: %s must name a readable %s image for the %s backend\n' "${image_var}" \
        "$([[ ${BACKEND} == libvirt ]] && printf qcow2 || printf OVA)" "${BACKEND}" >&2
      exit 69
    fi
  done
  for tool in ssh ssh-keygen scp; do
    if ! command -v "${tool}" >/dev/null 2>&1; then
      printf 'ERROR: %s is required for the %s backend\n' "${tool}" "${BACKEND}" >&2
      exit 69
    fi
  done
fi

__test_require_docker
__test_init
trap __test_cleanup EXIT INT TERM

binary=${__project_tmp_dir}/go/bin/casai
suite=${__run_dir}/guest-suite.sh
cp "${__test_dir}/guest-suite.sh" "${suite}"
chmod 0600 "${suite}"
__test_build_binary "${binary}"

vm_prefix=$(__test_name)
vm_names=()
vm_key=${__run_dir}/vm_ed25519
vm_key_pub=${vm_key}.pub
ssh_port=0
vbox_seed_dir=${__run_dir}/cidata
vbox_seed_iso=${__run_dir}/cidata.iso
vbox_maker=
if [[ ${BACKEND} != incus ]]; then
  umask 077
  ssh-keygen -q -t ed25519 -N '' -f "${vm_key}" -C casai-vm-test
fi
if [[ ${BACKEND} == virtualbox ]]; then
  for maker in xorriso genisoimage mkisofs; do
    if command -v "${maker}" >/dev/null 2>&1; then
      vbox_maker=${maker}
      break
    fi
  done
fi

op_timeout=${VIRT_OP_TIMEOUT:-600}
boot_wait=${VM_BOOT_WAIT:-180}
cpus=${VIRT_CPUS:-2}
memory_mb=${VIRT_MEM_MB:-4096}
disk_gb=${VIRT_DISK_GB:-10}
alpine=${ALPINE_STABLE:-3.25}
incus_image_systemd=images:debian/trixie
incus_image_openrc=images:alpine/${alpine}
vm_addr=

backend_create_incus() {
  local vm=$1 image=$2 secure=()
  [[ ${VIRT_SECUREBOOT:-default} != off ]] || secure=(-c security.secureboot=false)
  timeout "${op_timeout}" incus launch "${image}" "${vm}" --vm -c "limits.cpu=${cpus}" \
    -c "limits.memory=${memory_mb}MiB" -d "root,size=${disk_gb}GiB" "${secure[@]}"
}
backend_wait_incus() {
  local vm=$1 deadline=$((SECONDS + boot_wait))
  while ((SECONDS < deadline)); do
    timeout 3 incus exec "${vm}" -- true >/dev/null 2>&1 && return 0
    sleep 1
  done
  printf 'ERROR: Incus VM %s did not become ready in %ss\n' "${vm}" "${boot_wait}" >&2
  return 1
}
backend_exec_incus() {
  local vm=$1
  shift
  timeout "${op_timeout}" incus exec "${vm}" -- "$@"
}
backend_push_incus() { timeout "${op_timeout}" incus file push "$2" "$1$3"; }
backend_cycle_incus() {
  timeout "${op_timeout}" incus stop --force "$1"
  timeout "${op_timeout}" incus start "$1"
}
backend_delete_incus() {
  local vm=$1 found
  found=$(timeout 30 incus list "^${vm}$" --format csv -c n 2>/dev/null) || return 1
  if printf '%s\n' "${found}" | grep -Fx -- "${vm}" >/dev/null; then
    timeout "${op_timeout}" incus delete --force "${vm}"
  fi
}

backend_create_libvirt() {
  local vm=$1 image=$2 boot=()
  if [[ ${VIRT_SECUREBOOT:-default} == off ]]; then
    boot+=(--boot "firmware=efi,firmware.feature0.name=secure-boot,firmware.feature0.enabled=no")
  fi
  timeout "${op_timeout}" virt-install --connect qemu:///system --name "${vm}" --memory "${memory_mb}" \
    --vcpus "${cpus}" --import --disk "size=${disk_gb},backing_store=${image},format=qcow2" \
    --os-variant generic --cloud-init "clouduser-ssh-key=${vm_key_pub}" "${boot[@]}" --noautoconsole
  timeout "${op_timeout}" virsh -c qemu:///system schedinfo "${vm}" --live --config \
    "cpu_shares=${VIRT_CPU_SHARES:-256}"
}
backend_wait_libvirt() {
  local vm=$1 deadline=$((SECONDS + boot_wait)) raw address
  while ((SECONDS < deadline)); do
    raw=$(timeout 3 virsh -c qemu:///system domifaddr "${vm}" --source lease 2>/dev/null || true)
    address=$(printf '%s\n' "${raw}" | awk '$3 ~ /([0-9]{1,3}\.){3}[0-9]{1,3}\// {sub(/\/.*/, "", $3); print $3; exit}')
    if [[ -n ${address} ]]; then
      vm_addr=${address}
      if timeout 3 ssh -i "${vm_key}" -o BatchMode=yes -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null \
        -o ConnectTimeout=5 "clouduser@${vm_addr}" true >/dev/null 2>&1; then return 0; fi
    fi
    sleep 1
  done
  printf 'ERROR: libvirt guest %s did not accept SSH in %ss\n' "${vm}" "${boot_wait}" >&2
  return 1
}
backend_exec_libvirt() {
  local vm=$1
  shift
  local remote='sudo -n' argument quoted
  [[ -n ${vm_addr} ]] || {
    printf 'ERROR: libvirt VM address is unknown: %s\n' "${vm}" >&2
    return 1
  }
  for argument in "$@"; do
    printf -v quoted '%q' "${argument}"
    remote+=" ${quoted}"
  done
  timeout "${op_timeout}" ssh -i "${vm_key}" -o BatchMode=yes -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 "clouduser@${vm_addr}" "${remote}"
}
backend_push_libvirt() {
  local vm=$1 source=$2 target=$3
  [[ -n ${vm_addr} ]] || {
    printf 'ERROR: libvirt VM address is unknown: %s\n' "${vm}" >&2
    return 1
  }
  local temporary
  temporary="/tmp/casai-vm-test-$(basename -- "${target}")"
  timeout "${op_timeout}" scp -i "${vm_key}" -o BatchMode=yes -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null "${source}" "clouduser@${vm_addr}:${temporary}"
  timeout "${op_timeout}" ssh -i "${vm_key}" -o BatchMode=yes -o StrictHostKeyChecking=no \
    -o UserKnownHostsFile=/dev/null "clouduser@${vm_addr}" "sudo -n install -D -m 0644 '${temporary}' '${target}' && rm -f '${temporary}'"
}
backend_cycle_libvirt() {
  local vm=$1
  timeout "${op_timeout}" virsh -c qemu:///system destroy "${vm}"
  timeout "${op_timeout}" virsh -c qemu:///system start "${vm}"
}
backend_delete_libvirt() {
  local vm=$1
  timeout "${op_timeout}" virsh -c qemu:///system destroy "${vm}" >/dev/null 2>&1 || true
  timeout "${op_timeout}" virsh -c qemu:///system undefine "${vm}" --remove-all-storage --nvram >/dev/null 2>&1 || true
  ! timeout 30 virsh -c qemu:///system dominfo "${vm}" >/dev/null 2>&1
}

backend_create_virtualbox() {
  local vm=$1 image=$2 seeduser
  mkdir -p "${vbox_seed_dir}"
  chmod 0700 "${vbox_seed_dir}"
  cat >"${vbox_seed_dir}/meta-data" <<EOF
instance-id: ${vm}
local-hostname: ${vm}
EOF
  seeduser=$(cat "${vm_key_pub}")
  cat >"${vbox_seed_dir}/user-data" <<EOF
#cloud-config
users:
  - name: clouduser
    lock_passwd: true
    ssh_authorized_keys:
      - ${seeduser}
    sudo: ALL=(ALL) NOPASSWD:ALL
    groups: [sudo, wheel]
EOF
  chmod 0600 "${vbox_seed_dir}/meta-data" "${vbox_seed_dir}/user-data"
  if [[ ${vbox_maker} == xorriso ]]; then
    timeout "${op_timeout}" xorriso -as mkisofs -volid cidata -joliet -rock -o "${vbox_seed_iso}" "${vbox_seed_dir}"
  else
    timeout "${op_timeout}" "${vbox_maker}" -volid cidata -joliet -rock -o "${vbox_seed_iso}" "${vbox_seed_dir}"
  fi
  timeout "${op_timeout}" VBoxManage import "${image}" --vsys 0 --vmname "${vm}" --cpus "${cpus}" --memory "${memory_mb}"
  timeout "${op_timeout}" VBoxManage storagectl "${vm}" --name cidata --add sata
  timeout "${op_timeout}" VBoxManage storageattach "${vm}" --storagectl cidata --port 0 --device 0 --type dvddrive --medium "${vbox_seed_iso}"
  ssh_port=$((64500 + RANDOM % 500))
  timeout "${op_timeout}" VBoxManage modifyvm "${vm}" --natpf1 "ssh,tcp,127.0.0.1,${ssh_port},,22"
  if [[ ${VIRT_SECUREBOOT:-default} == off ]]; then
    timeout "${op_timeout}" VBoxManage modifyvm "${vm}" --firmware efi
  fi
  timeout "${op_timeout}" VBoxManage modifyvm "${vm}" --vm-process-priority low
  timeout "${op_timeout}" VBoxManage startvm "${vm}" --type headless
}
backend_wait_virtualbox() {
  local vm=$1 deadline=$((SECONDS + boot_wait))
  while ((SECONDS < deadline)); do
    if timeout 3 ssh -i "${vm_key}" -p "${ssh_port}" -o BatchMode=yes -o StrictHostKeyChecking=no \
      -o UserKnownHostsFile=/dev/null -o ConnectTimeout=5 clouduser@127.0.0.1 true >/dev/null 2>&1; then return 0; fi
    sleep 1
  done
  printf 'ERROR: VirtualBox guest %s did not accept SSH in %ss\n' "${vm}" "${boot_wait}" >&2
  return 1
}
backend_exec_virtualbox() {
  local vm=$1
  shift
  local remote='sudo -n' argument quoted
  for argument in "$@"; do
    printf -v quoted '%q' "${argument}"
    remote+=" ${quoted}"
  done
  timeout "${op_timeout}" ssh -i "${vm_key}" -p "${ssh_port}" -o BatchMode=yes \
    -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null -o ConnectTimeout=10 clouduser@127.0.0.1 "${remote}"
}
backend_push_virtualbox() {
  local vm=$1 source=$2 target=$3
  local temporary
  temporary="/tmp/casai-vm-test-$(basename -- "${target}")"
  timeout "${op_timeout}" scp -P "${ssh_port}" -i "${vm_key}" -o BatchMode=yes \
    -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null "${source}" "clouduser@127.0.0.1:${temporary}"
  timeout "${op_timeout}" ssh -i "${vm_key}" -p "${ssh_port}" -o BatchMode=yes \
    -o StrictHostKeyChecking=no -o UserKnownHostsFile=/dev/null clouduser@127.0.0.1 \
    "sudo -n install -D -m 0644 '${temporary}' '${target}' && rm -f '${temporary}'"
}
backend_cycle_virtualbox() {
  local vm=$1
  timeout "${op_timeout}" VBoxManage controlvm "${vm}" poweroff
  timeout "${op_timeout}" VBoxManage startvm "${vm}" --type headless
}
backend_delete_virtualbox() {
  local vm=$1
  timeout "${op_timeout}" VBoxManage controlvm "${vm}" poweroff >/dev/null 2>&1 || true
  timeout "${op_timeout}" VBoxManage unregistervm "${vm}" --delete >/dev/null 2>&1 || true
  ! timeout 30 VBoxManage showvminfo "${vm}" >/dev/null 2>&1
}

backend_call() { "backend_${1}_${BACKEND}" "${@:2}"; }

cleanup_vms() {
  local name failed=0
  for name in "${vm_names[@]}"; do
    if ! backend_call delete "${name}"; then
      printf 'ERROR: failed to verify cleanup of owned VM %s\n' "${name}" >&2
      failed=1
    fi
  done
  __test_cleanup || failed=1
  return "${failed}"
}
trap cleanup_vms EXIT INT TERM

wait_vm() { backend_call wait "$1"; }
vm_exec() { backend_call exec "$@"; }
vm_push() { backend_call push "$@"; }

run_vm() {
  local init=$1 image name init_name service_pid_before service_pid_after unit_file attempt state network_ready=false
  name="${vm_prefix}-${init}"
  vm_names+=("${name}")
  if [[ ${BACKEND} == incus ]]; then
    if [[ ${init} == systemd ]]; then image=${incus_image_systemd}; else image=${incus_image_openrc}; fi
  elif [[ ${init} == systemd ]]; then image=${VIRT_IMAGE_SYSTEMD}; else image=${VIRT_IMAGE_OPENRC}; fi

  printf 'Starting %s VM %s from %s\n' "${BACKEND}" "${name}" "${image}"
  backend_call create "${name}" "${image}"
  wait_vm "${name}"
  if [[ ${BACKEND} == incus ]]; then
    for ((attempt = 0; attempt < 60; attempt++)); do
      if vm_exec "${name}" sh -c 'ip route | grep "^default" >/dev/null' >/dev/null 2>&1; then
        network_ready=true
        break
      fi
      sleep 1
    done
    [[ ${network_ready} == true ]] || {
      printf 'ERROR: guest network did not become ready in %s\n' "${name}" >&2
      return 1
    }
  fi
  vm_exec "${name}" sh -c 'grep -qw hypervisor /proc/cpuinfo' || {
    printf 'ERROR: guest %s has no hypervisor CPU flag\n' "${name}" >&2
    return 1
  }
  vm_exec "${name}" sh -c '! grep -qE "lxc|docker" /proc/1/cgroup' || {
    printf 'ERROR: guest %s appears to be a container\n' "${name}" >&2
    return 1
  }
  init_name=$(vm_exec "${name}" cat /proc/1/comm)
  if [[ ${init} == systemd ]]; then
    [[ ${init_name} == systemd ]] || {
      printf 'ERROR: PID 1 is %s in %s\n' "${init_name}" "${name}" >&2
      return 1
    }
    for ((attempt = 0; attempt < 90; attempt++)); do
      state=$(vm_exec "${name}" systemctl is-system-running 2>/dev/null || true)
      [[ -n ${state} && ${state} != starting ]] && break
      sleep 1
    done
    [[ -n ${state} && ${state} != starting ]] || {
      printf 'ERROR: systemd did not become ready in %s\n' "${name}" >&2
      return 1
    }
    vm_exec "${name}" sh -c 'apt-get update -qq && DEBIAN_FRONTEND=noninteractive apt-get install -y -qq bash curl jq file'
    unit_file=/etc/systemd/system/casai.service
  else
    [[ ${init_name} == init ]] || {
      printf 'ERROR: PID 1 is %s in %s\n' "${init_name}" "${name}" >&2
      return 1
    }
    vm_exec "${name}" sh -c 'apk add --no-cache bash curl jq file tzdata ca-certificates'
    unit_file=/etc/init.d/casai
  fi
  vm_push "${name}" "${binary}" /usr/local/bin/casai
  vm_push "${name}" "${suite}" /run/casai-guest-suite.sh
  vm_exec "${name}" chmod 0755 /usr/local/bin/casai /run/casai-guest-suite.sh
  vm_exec "${name}" mkdir -p /etc/casapps/casai /var/lib/casapps/casai
  vm_exec "${name}" sh -c 'printf "server:\\n  address: 127.0.0.1\\n  port: 64580\\n" > /etc/casapps/casai/server.yml; chmod 0600 /etc/casapps/casai/server.yml'
  vm_exec "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --install
  vm_exec "${name}" test -f "${unit_file}"
  if [[ ${init} == systemd ]]; then
    vm_exec "${name}" systemctl is-enabled casai
    vm_exec "${name}" systemctl is-active casai
    service_pid_before=$(vm_exec "${name}" systemctl show -p MainPID --value casai)
  else
    vm_exec "${name}" rc-service casai status
    service_pid_before=$(vm_exec "${name}" cat /var/run/casapps-casai.pid)
  fi
  for ((attempt = 0; attempt < 60; attempt++)); do
    if vm_exec "${name}" curl -q -fsS --max-time 3 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then break; fi
    sleep 1
  done
  ((attempt < 60)) || {
    printf 'ERROR: service health unavailable in %s\n' "${name}" >&2
    return 1
  }
  vm_exec "${name}" env CASAI_SERVER_RUNNING=1 CASAI_BINARY=/usr/local/bin/casai \
    CASAI_BASE_URL=http://127.0.0.1:64580 CASAI_RUN_DIR=/root/.local/tmp/casapps/casai/runs/casai-vm \
    CASAI_CONFIG_DIR=/etc/casapps/casai sh /run/casai-guest-suite.sh
  vm_exec "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service restart
  if [[ ${init} == systemd ]]; then
    service_pid_after=$(vm_exec "${name}" systemctl show -p MainPID --value casai)
  else service_pid_after=$(vm_exec "${name}" cat /var/run/casapps-casai.pid); fi
  [[ -n ${service_pid_before} && -n ${service_pid_after} && ${service_pid_before} != "${service_pid_after}" ]] || {
    printf 'ERROR: service restart did not change its PID (%s to %s) in %s\n' "${service_pid_before}" "${service_pid_after}" "${name}" >&2
    return 1
  }
  vm_exec "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service stop
  vm_exec "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service start
  printf 'Cold power cycling VM %s\n' "${name}"
  backend_call cycle "${name}"
  vm_wait "${name}"
  for ((attempt = 0; attempt < 120; attempt++)); do
    if vm_exec "${name}" curl -q -fsS --max-time 3 http://127.0.0.1:64580/server/healthz >/dev/null 2>&1; then break; fi
    sleep 1
  done
  ((attempt < 120)) || {
    printf 'ERROR: service did not recover after power cycle in %s\n' "${name}" >&2
    return 1
  }
  vm_exec "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --disable
  if [[ ${init} == systemd ]]; then
    if vm_exec "${name}" systemctl is-active casai; then
      printf 'ERROR: service remained active after disable in %s\n' "${name}" >&2
      return 1
    fi
    if vm_exec "${name}" systemctl is-enabled casai; then
      printf 'ERROR: service remained enabled after disable in %s\n' "${name}" >&2
      return 1
    fi
  elif vm_exec "${name}" rc-service casai status; then
    printf 'ERROR: OpenRC service remained active after disable in %s\n' "${name}" >&2
    return 1
  fi
  vm_exec "${name}" test -f "${unit_file}"
  vm_exec "${name}" env CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --install
  vm_exec "${name}" sh -c 'printf "y\\n" | CONFIG_DIR=/etc/casapps/casai PORT=64580 casai --server system --service --uninstall'
  if vm_exec "${name}" test -e "${unit_file}"; then
    printf 'ERROR: uninstall kept %s in %s\n' "${unit_file}" "${name}" >&2
    return 1
  fi
}

for init in "${modes[@]}"; do run_vm "${init}"; done
printf 'VM tests completed successfully (%s on %s)\n' "${modes[*]}" "${BACKEND}"
