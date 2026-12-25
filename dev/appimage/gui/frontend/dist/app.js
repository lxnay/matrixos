(() => {
  const goApp = () => window.go && window.go.main && window.go.main.App;
  const rt = () => window.runtime;
  const $ = (id) => document.getElementById(id);
  const maxLines = 4000;

  let usbDevices = [];
  let bootableDisks = [];
  let flashRunning = false;
  let bootRunning = false;
  let buildRunning = false;
  let pickedBootPath = "";
  let pickedFlashPath = "";
  let imgReqId = 0;
  let usbReqId = 0;
  let flavorReqId = 0;

  function stripNonSgrEscapes(s) {
    return s
      .replace(/\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)/g, "")
      .replace(/\x1b\[[0-9;?]*[ -/]*[@-~]/g, (seq) => (/^\x1b\[[0-9;]*m$/.test(seq) ? seq : ""))
      .replace(/\x1b[()#%*+\-/][0-9A-Za-z]/g, "")
      .replace(/\x1b[=>c78DEHMNOPVWXZ\\^_]/g, "");
  }

  function appendAnsiSpan(parent, text, classes) {
    if (!text) return;
    if (classes.size === 0) {
      parent.appendChild(document.createTextNode(text));
      return;
    }
    const span = document.createElement("span");
    span.className = Array.from(classes).join(" ");
    span.textContent = text;
    parent.appendChild(span);
  }

  function appendLineTo(el, raw, followScroll = true) {
    const cleaned = stripNonSgrEscapes(String(raw ?? ""));
    const segments = cleaned.split("\r").filter((s) => s.length > 0);
    const line = segments.length > 0 ? segments[segments.length - 1] : "";
    const div = document.createElement("div");
    if (!line) {
      div.textContent = "\u00a0";
    } else {
      const parts = line.split(/(\x1b\[[0-9;]*m)/g);
      let classes = new Set();
      for (const part of parts) {
        const m = part.match(/^\x1b\[([0-9;]*)m$/);
        if (m) {
          if (m[1] === "" || m[1] === "0") {
            classes.clear();
          } else {
            for (const code of m[1].split(";")) {
              if (code === "0") classes.clear();
              else if (code === "1") classes.add("a-bold");
              else if (["30","31","32","33","34","35","36","37","90"].includes(code)) {
                for (const c of Array.from(classes)) {
                  if (/^a-\d+$/.test(c)) classes.delete(c);
                }
                classes.add("a-" + code);
              }
            }
          }
          continue;
        }
        appendAnsiSpan(div, part, classes);
      }
    }
    el.appendChild(div);
    while (el.childElementCount > maxLines) el.removeChild(el.firstChild);
    if (followScroll) el.scrollTop = el.scrollHeight;
  }

  function formatBytes(bytes) {
    if (bytes < 1024) return `${bytes} B`;
    const units = ["KiB", "MiB", "GiB", "TiB"];
    let val = bytes / 1024;
    let u = 0;
    while (val >= 1024 && u < units.length - 1) {
      val /= 1024;
      u++;
    }
    return `${val.toFixed(2)} ${units[u]}`;
  }

  function parseIntOr(id, fallback) {
    const n = parseInt($(id).value, 10);
    return Number.isNaN(n) ? fallback : n;
  }

  function readForm() {
    const flavors = Array.from(document.querySelectorAll("#flavors input:checked")).map((el) => el.value);
    return {
      subcommand: $("subcommand").value,
      flavors,
      resume: $("resume").checked,
      forceRelease: $("forceRelease").checked,
      forceImages: $("forceImages").checked,
      skipImages: $("skipImages").checked,
      verbose: $("verbose").checked,
      gitRepo: $("gitRepo").value.trim(),
      gitBranch: $("gitBranch").value.trim(),
      localRepoPath: $("localRepoPath").value.trim(),
      privateKeysDir: $("privateKeysDir").value.trim(),
      enableGpg: $("enableGpg").checked,
      bootloader: $("bootloader").value,
      bootFilesystemType: $("bootFilesystemType").value,
      imageSize: $("imageSize").value.trim() || "32G",
      createQcow2: $("createQcow2").checked,
      imageTests: $("imageTests").checked,
      encryption: $("encryption").checked,
      encryptionKey: $("encryptionKey").value,
      vmMemoryGiB: parseIntOr("vmMemoryGiB", 8),
      vmCPUs: parseIntOr("vmCPUs", 4),
      diskSizeGiB: parseIntOr("diskSizeGiB", 120),
      useKVM: $("useKVM").checked,
      cacheDir: $("cacheDir").value.trim(),
      outputDir: $("outputDir").value.trim(),
    };
  }

  function syncStageFlags() {
    const sub = $("subcommand").value;
    const allowFlavors = sub !== "images";
    for (const el of document.querySelectorAll("#flavors input")) el.disabled = !allowFlavors;
    $("resume").disabled = sub !== "all" && sub !== "seeds";
    $("forceRelease").disabled = sub !== "all";
    $("forceImages").disabled = sub !== "all";
    $("skipImages").disabled = sub !== "all";
  }

  function renderFlavors(flavors, selectedList) {
    const container = $("flavors");
    if (!container || !Array.isArray(flavors) || flavors.length === 0) return;
    const selected = new Set(selectedList || []);
    container.textContent = "";
    for (const f of flavors) {
      const label = document.createElement("label");
      label.className = "chip";
      const input = document.createElement("input");
      input.type = "checkbox";
      input.value = f;
      input.checked = selected.size === 0 || selected.has(f);
      label.appendChild(input);
      label.appendChild(document.createTextNode(" " + f));
      container.appendChild(label);
    }
    syncStageFlags();
  }

  async function refreshFlavors(localRepoPath, selectedList) {
    if (!goApp() || !goApp().ListFlavors) return;
    const reqId = ++flavorReqId;
    try {
      const flavors = await goApp().ListFlavors(localRepoPath || "");
      if (reqId !== flavorReqId) return;
      renderFlavors(flavors, selectedList);
    } catch (_) {
      // Keep existing flavor chips on discovery error.
    }
  }

  function applyForm(cfg) {
    $("subcommand").value = cfg.subcommand || "all";
    const selected = new Set(cfg.flavors || []);
    for (const el of document.querySelectorAll("#flavors input")) {
      el.checked = selected.size === 0 || selected.has(el.value);
    }
    $("resume").checked = !!cfg.resume;
    $("forceRelease").checked = !!cfg.forceRelease;
    $("forceImages").checked = !!cfg.forceImages;
    $("skipImages").checked = !!cfg.skipImages;
    $("verbose").checked = !!cfg.verbose;
    $("gitRepo").value = cfg.gitRepo || "";
    $("gitBranch").value = cfg.gitBranch || "";
    $("localRepoPath").value = cfg.localRepoPath || "";
    $("privateKeysDir").value = cfg.privateKeysDir || "";
    $("enableGpg").checked = !!cfg.enableGpg;
    $("bootloader").value = cfg.bootloader || "systemd-boot";
    $("bootFilesystemType").value = cfg.bootFilesystemType || "vfat";
    $("imageSize").value = cfg.imageSize || "32G";
    $("createQcow2").checked = !!cfg.createQcow2;
    $("imageTests").checked = !!cfg.imageTests;
    $("encryption").checked = !!cfg.encryption;
    $("encryptionKey").value = cfg.encryptionKey || "";
    $("encKeyField").hidden = !cfg.encryption;
    $("vmMemoryGiB").value = cfg.vmMemoryGiB || 8;
    $("vmCPUs").value = cfg.vmCPUs || 4;
    $("diskSizeGiB").value = cfg.diskSizeGiB || 120;
    $("useKVM").checked = cfg.useKVM !== false;
    $("cacheDir").value = cfg.cacheDir || "";
    $("outputDir").value = cfg.outputDir || "";
    syncStageFlags();
  }

  function renderPreflight(pf) {
    const badges = $("preflight-badges");
    badges.textContent = "";
    const add = (text, cls) => {
      const span = document.createElement("span");
      span.className = "badge " + cls;
      span.textContent = text;
      badges.appendChild(span);
    };
    add(pf.kvmAvailable ? "KVM OK" : "KVM Off (TCG)", pf.kvmAvailable ? "ok" : "warn");
    add(pf.qemuFound ? "QEMU OK" : "QEMU Missing", pf.qemuFound ? "ok" : "err");
    add(pf.assetsReady ? "Stage 0 OK" : "Stage 0 Missing", pf.assetsReady ? "ok" : "err");
    add(`${pf.hostCPUs} CPUs · ${pf.hostRAMGiB} GiB RAM`, "ok");

    const warnBox = $("warnings-box");
    warnBox.textContent = "";
    if (pf.warnings && pf.warnings.length > 0) {
      warnBox.hidden = false;
      pf.warnings.forEach((w, idx) => {
        if (idx > 0) warnBox.appendChild(document.createElement("br"));
        warnBox.appendChild(document.createTextNode(w));
      });
    } else {
      warnBox.hidden = true;
    }
  }

  function setBuildRunning(running, action) {
    buildRunning = running;
    $("btn-build").disabled = running;
    $("btn-check").disabled = running;
    $("btn-clean-chroots").disabled = running;
    $("btn-wipe-cache").disabled = running;
    $("btn-stop").disabled = !running;
    $("run-state").textContent = running ? `Running: ${action}` : "Idle";
  }

  function setBootRunning(running) {
    bootRunning = running;
    $("btn-boot-start").disabled = running;
    $("btn-boot-stop").disabled = !running;
    $("bootImageSelect").disabled = running;
    $("bootDisplayMode").disabled = running;
    $("bootMemoryGiB").disabled = running;
    $("bootCPUs").disabled = running;
    $("bootSSHPort").disabled = running;
    $("bootUseKVM").disabled = running;
    $("btn-boot-refresh").disabled = running;
    $("btn-boot-browse").disabled = running;
    if (running) {
      $("bootSnapshot").disabled = true;
    } else {
      syncBootSnapshotControl();
    }
    $("boot-state").textContent = running ? "Running" : "Idle";
  }

  function setFlashRunning(running) {
    flashRunning = running;
    $("btn-flash-stop").disabled = !running;
    $("flashImageSelect").disabled = running;
    $("flashDeviceSelect").disabled = running;
    $("btn-flash-img-refresh").disabled = running;
    $("btn-flash-dev-refresh").disabled = running;
    $("btn-flash-browse").disabled = running;
    $("flashConfirm").disabled = running;
    $("flash-state").textContent = running ? "Flashing..." : "Idle";
    updateFlashButton();
  }

  function showBuildSummary(res) {
    const card = $("summary-card");
    card.hidden = false;
    card.className = "card summary-card " + (res.success ? "ok" : "err");
    $("summary-title").textContent = res.success ? `${res.action} completed` : `${res.action} failed (exit ${res.exitCode})`;
    $("summary-meta").textContent = res.duration || "";
    const body = $("summary-body");
    body.textContent = "";
    const addLine = (label, codeText) => {
      const div = document.createElement("div");
      if (codeText !== undefined) {
        div.appendChild(document.createTextNode(label));
        const code = document.createElement("code");
        code.textContent = codeText;
        div.appendChild(code);
      } else {
        div.textContent = label;
      }
      body.appendChild(div);
    };
    if (res.error) addLine(res.error);
    if (res.logFile) addLine("Log: ", res.logFile);
    if (res.outputDir) addLine("Output: ", res.outputDir);
    if (res.artifacts && res.artifacts.length > 0) {
      const ul = document.createElement("ul");
      ul.className = "artifact-list";
      for (const a of res.artifacts) {
        const li = document.createElement("li");
        const nameSpan = document.createElement("span");
        nameSpan.textContent = a.name;
        const sizeSpan = document.createElement("span");
        sizeSpan.textContent = formatBytes(a.size);
        li.appendChild(nameSpan);
        li.appendChild(sizeSpan);
        ul.appendChild(li);
      }
      body.appendChild(ul);
    }
    if (res.success) refreshOutputImages();
  }

  function isCompressedBootImage(path) {
    return path.endsWith(".img.xz") || path.endsWith(".img.gz") || path.endsWith(".img.bz2");
  }

  function isPhysicalDiskPath(path) {
    return /^\/dev\/[a-zA-Z0-9]+$/.test(path);
  }

  function fillBootSelect(images, disks) {
    const sel = $("bootImageSelect");
    const prev = sel.value || pickedBootPath;
    sel.textContent = "";

    const imgList = images || [];
    const diskList = disks || [];
    if (imgList.length === 0 && diskList.length === 0 && !pickedBootPath) {
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = "No bootable images or drives found";
      sel.appendChild(opt);
      return;
    }

    if (pickedBootPath && !imgList.some((i) => i.path === pickedBootPath) && !diskList.some((d) => d.path === pickedBootPath)) {
      const group = document.createElement("optgroup");
      group.label = "Selected File";
      const opt = document.createElement("option");
      opt.value = pickedBootPath;
      opt.textContent = pickedBootPath.split("/").pop();
      group.appendChild(opt);
      sel.appendChild(group);
    }

    if (imgList.length > 0) {
      const group = document.createElement("optgroup");
      group.label = "Disk Images";
      for (const item of imgList) {
        const opt = document.createElement("option");
        opt.value = item.path;
        opt.textContent = `${item.name} (${formatBytes(item.size)})`;
        group.appendChild(opt);
      }
      sel.appendChild(group);
    }

    if (diskList.length > 0) {
      const group = document.createElement("optgroup");
      group.label = "USB & EFI Drives (Read-Only Snapshot)";
      for (const d of diskList) {
        const label = [d.vendor, d.model].filter(Boolean).join(" ") || "Disk";
        const tags = [];
        if (d.isUSB) tags.push("USB");
        if (d.hasEFI) tags.push("EFI");
        if (!d.readable) tags.push("no read perm");
        const opt = document.createElement("option");
        opt.value = d.path;
        opt.textContent = `${label} (${d.sizeHuman}) — ${d.path} [${tags.join(", ")}]`;
        group.appendChild(opt);
      }
      sel.appendChild(group);
    }

    if (prev && Array.from(sel.options).some((o) => o.value === prev)) sel.value = prev;
  }

  function fillImageSelect(selId, items, emptyText, pickedPath) {
    const sel = $(selId);
    const prev = sel.value || pickedPath;
    sel.textContent = "";
    const list = items || [];
    if (list.length === 0 && !pickedPath) {
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = emptyText;
      sel.appendChild(opt);
      return;
    }
    if (pickedPath && !list.some((i) => i.path === pickedPath)) {
      const opt = document.createElement("option");
      opt.value = pickedPath;
      opt.textContent = pickedPath.split("/").pop();
      sel.appendChild(opt);
    }
    for (const item of list) {
      const opt = document.createElement("option");
      opt.value = item.path;
      opt.textContent = `${item.name} (${formatBytes(item.size)})`;
      sel.appendChild(opt);
    }
    if (prev && Array.from(sel.options).some((o) => o.value === prev)) sel.value = prev;
  }

  function addPickedImage(selId, path) {
    if (!path) return;
    const sel = $(selId);
    for (const opt of Array.from(sel.options)) {
      if (opt.value === "") opt.remove();
    }
    if (!Array.from(sel.options).some((o) => o.value === path)) {
      const opt = document.createElement("option");
      opt.value = path;
      opt.textContent = path.split("/").pop();
      sel.insertBefore(opt, sel.firstChild);
    }
    sel.value = path;
  }

  function syncBootSnapshotControl() {
    const snap = $("bootSnapshot");
    const warn = $("boot-disk-warn");
    const val = $("bootImageSelect").value;
    const isDisk = isPhysicalDiskPath(val);
    const lockSnap = isCompressedBootImage(val) || isDisk;
    if (snap) {
      if (lockSnap) {
        snap.checked = true;
        snap.disabled = true;
      } else if (!bootRunning) {
        snap.disabled = false;
      }
    }
    if (!warn) return;
    if (!isDisk) {
      warn.hidden = true;
      return;
    }
    const disk = bootableDisks.find((d) => d.path === val);
    const notes = [];
    if (disk && disk.mounted && disk.mounted.length > 0) {
      notes.push(`Warning: partitions are mounted (${disk.mounted.join(", ")}). Writes are discarded in RAM, so guest views may miss host cache updates.`);
    }
    if (disk && !disk.readable) {
      notes.push(`Read permission denied on ${disk.path}. Grant temporary access with: sudo setfacl -m u:$USER:r ${disk.path}`);
    }
    if (notes.length > 0) {
      warn.hidden = false;
      warn.textContent = notes.join(" ");
    } else {
      warn.hidden = true;
    }
  }

  async function refreshOutputImages() {
    if (!goApp()) return;
    const reqId = ++imgReqId;
    const outDir = $("outputDir").value.trim();
    try {
      const imgs = await goApp().ListOutputImages(outDir);
      if (reqId !== imgReqId) return;
      bootableDisks = (imgs && imgs.disks) || [];
      fillBootSelect(imgs && imgs.bootable, bootableDisks);
      fillImageSelect("flashImageSelect", imgs && imgs.flashable, "No flashable images found in Output Dir", pickedFlashPath);
      syncBootSnapshotControl();
      updateFlashButton();
    } catch (err) {
      if (reqId !== imgReqId) return;
      appendLineTo($("boot-terminal"), `[error] Failed to list images/drives: ${err}`);
    }
  }

  async function refreshUSBDevices() {
    if (!goApp()) return;
    const reqId = ++usbReqId;
    let list = [];
    try {
      list = (await goApp().ListUSBDevices()) || [];
    } catch (err) {
      if (reqId !== usbReqId) return;
      usbDevices = [];
      appendLineTo($("flash-terminal"), `[error] USB scan failed: ${err}`);
    }
    if (reqId !== usbReqId) return;
    usbDevices = list;
    const sel = $("flashDeviceSelect");
    const prev = sel.value;
    sel.textContent = "";
    if (usbDevices.length === 0) {
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = "No removable USB drives detected";
      sel.appendChild(opt);
    } else {
      for (const d of usbDevices) {
        const label = [d.vendor, d.model].filter(Boolean).join(" ") || "USB Drive";
        const opt = document.createElement("option");
        opt.value = d.path;
        opt.textContent = `${label} (${d.sizeHuman}) — ${d.path}`;
        sel.appendChild(opt);
      }
      if (prev && usbDevices.some((d) => d.path === prev)) sel.value = prev;
    }
    updateMountedWarning();
    updateFlashButton();
  }

  function updateMountedWarning() {
    const dev = usbDevices.find((d) => d.path === $("flashDeviceSelect").value);
    const box = $("flash-mounted-warn");
    if (dev && dev.mounted && dev.mounted.length > 0) {
      box.hidden = false;
      box.textContent = `Mounted drive/partitions will be unmounted before flashing: ${dev.mounted.join(", ")}`;
    } else {
      box.hidden = true;
    }
  }

  function updateFlashButton() {
    const ready = !flashRunning &&
      $("flashConfirm").checked &&
      $("flashImageSelect").value !== "" &&
      $("flashDeviceSelect").value !== "";
    $("btn-flash-start").disabled = !ready;
  }

  function switchTab(name) {
    for (const btn of document.querySelectorAll(".tab")) {
      const active = btn.dataset.tab === name;
      btn.classList.toggle("active", active);
      btn.setAttribute("aria-selected", active ? "true" : "false");
    }
    for (const pane of document.querySelectorAll(".tab-pane")) {
      pane.classList.toggle("active", pane.id === `tab-${name}`);
    }
    if (name === "boot" || name === "flash") refreshOutputImages();
    if (name === "flash") refreshUSBDevices();
  }

  function bindEvents() {
    for (const btn of document.querySelectorAll(".tab")) {
      btn.addEventListener("click", () => switchTab(btn.dataset.tab));
    }

    if (rt()) {
      rt().EventsOn("terminal:line", (l) => appendLineTo($("terminal"), l, $("autoscroll").checked));
      rt().EventsOn("run:status", (s) => setBuildRunning(s.running, s.action));
      rt().EventsOn("run:complete", showBuildSummary);

      rt().EventsOn("testvm:line", (l) => appendLineTo($("boot-terminal"), l));
      rt().EventsOn("testvm:status", setBootRunning);
      rt().EventsOn("testvm:complete", (res) => {
        const card = $("boot-summary");
        card.hidden = false;
        card.className = "card summary-card " + (res.success ? "ok" : "err");
        $("boot-summary-title").textContent = res.success ? "VM session ended" : "VM failed";
        $("boot-summary-meta").textContent = res.duration || "";
        const modeText = res.persistWrites ? "persistent read-write mode" : "non-destructive RAM snapshot mode";
        $("boot-summary-body").textContent = res.error || `Booted ${res.imagePath} in ${modeText}.`;
      });

      rt().EventsOn("flash:line", (l) => appendLineTo($("flash-terminal"), l));
      rt().EventsOn("flash:status", setFlashRunning);
      rt().EventsOn("flash:complete", (res) => {
        const card = $("flash-summary");
        card.hidden = false;
        card.className = "card summary-card " + (res.success ? "ok" : "err");
        $("flash-summary-title").textContent = res.success ? "Flash complete" : "Flash failed";
        $("flash-summary-meta").textContent = res.duration || "";
        $("flash-summary-body").textContent = res.error || `Wrote ${res.imagePath} to ${res.devicePath}. Safe to unplug.`;
        $("flashConfirm").checked = false;
        updateFlashButton();
      });
    }

    $("subcommand").addEventListener("change", syncStageFlags);
    $("encryption").addEventListener("change", () => {
      $("encKeyField").hidden = !$("encryption").checked;
    });
    $("outputDir").addEventListener("change", refreshOutputImages);
    $("localRepoPath").addEventListener("change", () => refreshFlavors($("localRepoPath").value.trim()));
    $("flashConfirm").addEventListener("change", updateFlashButton);
    $("flashImageSelect").addEventListener("change", updateFlashButton);
    $("flashDeviceSelect").addEventListener("change", () => { updateMountedWarning(); updateFlashButton(); });

    for (const btn of document.querySelectorAll("[data-browse]")) {
      btn.addEventListener("click", async () => {
        const target = btn.getAttribute("data-browse");
        try {
          const picked = await goApp().BrowseDirectory("Select directory", $(target).value);
          if (picked) {
            $(target).value = picked;
            if (target === "outputDir") refreshOutputImages();
            if (target === "localRepoPath") refreshFlavors(picked);
          }
        } catch (err) {
          appendLineTo($("terminal"), `[error] ${err}`);
        }
      });
    }

    $("btn-load").addEventListener("click", async () => {
      try {
        const res = await goApp().LoadConfigFile();
        if (res && res.loaded) {
          await refreshFlavors(res.config.localRepoPath, res.config.flavors);
          applyForm(res.config);
          appendLineTo($("terminal"), `[ui] Loaded configuration profile: ${res.path}`);
          refreshOutputImages();
        }
      } catch (err) {
        appendLineTo($("terminal"), `[error] Load failed: ${err}`);
      }
    });

    $("btn-save").addEventListener("click", async () => {
      try {
        const saved = await goApp().SaveConfigFile(readForm());
        if (saved) appendLineTo($("terminal"), `[ui] Saved config to ${saved}`);
      } catch (err) {
        appendLineTo($("terminal"), `[error] Save failed: ${err}`);
      }
    });

    const startStage0 = async (action, fn) => {
      if (buildRunning) return;
      const cfg = readForm();
      if (action === "build" && cfg.subcommand !== "images" && cfg.flavors.length === 0) {
        appendLineTo($("terminal"), "[error] Select at least one flavor.");
        return;
      }
      $("summary-card").hidden = true;
      setBuildRunning(true, action);
      try {
        await fn(cfg);
      } catch (err) {
        setBuildRunning(false, "");
        appendLineTo($("terminal"), `[error] ${err}`);
      }
    };

    $("btn-build").addEventListener("click", () => startStage0("build", (cfg) => goApp().StartBuild(cfg)));
    $("btn-check").addEventListener("click", () => startStage0("check", (cfg) => goApp().RunEnvCheck(cfg)));
    $("btn-clean-chroots").addEventListener("click", () => startStage0("clean-chroots", (cfg) => goApp().CleanChroots(cfg)));
    $("btn-wipe-cache").addEventListener("click", async () => {
      const dir = $("cacheDir").value.trim();
      if (!dir) {
        appendLineTo($("terminal"), "[error] Cache Dir is empty.");
        return;
      }
      if (!confirm(`Delete workspace.img inside ${dir}?`)) return;
      try {
        await goApp().WipeWorkspaceCache(dir);
        appendLineTo($("terminal"), `[ui] Removed workspace.img from ${dir}`);
      } catch (err) {
        appendLineTo($("terminal"), `[error] ${err}`);
      }
    });
    $("btn-stop").addEventListener("click", () => goApp().StopBuild());
    $("btn-clear").addEventListener("click", () => { $("terminal").textContent = ""; });
    $("btn-copy").addEventListener("click", async () => {
      try {
        if (rt() && rt().ClipboardSetText) {
          await rt().ClipboardSetText($("terminal").innerText);
        } else {
          await navigator.clipboard.writeText($("terminal").innerText);
        }
        appendLineTo($("terminal"), "[ui] Console output copied to clipboard.");
      } catch (err) {
        appendLineTo($("terminal"), `[error] Copy failed: ${err}`);
      }
    });

    $("bootImageSelect").addEventListener("change", syncBootSnapshotControl);
    $("btn-boot-refresh").addEventListener("click", refreshOutputImages);
    $("btn-boot-browse").addEventListener("click", async () => {
      try {
        const picked = await goApp().BrowseImageFile("Select Bootable Image", "*.qcow2;*.img;*.img.xz;*.img.gz;*.img.bz2");
        if (picked) {
          pickedBootPath = picked;
          addPickedImage("bootImageSelect", picked);
          syncBootSnapshotControl();
        }
      } catch (err) {
        appendLineTo($("boot-terminal"), `[error] Browse failed: ${err}`);
      }
    });
    $("btn-boot-start").addEventListener("click", async () => {
      if (bootRunning) return;
      $("boot-summary").hidden = true;
      setBootRunning(true);
      try {
        await goApp().StartTestVM({
          imagePath: $("bootImageSelect").value,
          displayMode: $("bootDisplayMode").value,
          memoryGiB: parseIntOr("bootMemoryGiB", 4),
          cpus: parseIntOr("bootCPUs", 4),
          sshPort: parseIntOr("bootSSHPort", 0),
          useKVM: $("bootUseKVM").checked,
          cacheDir: $("cacheDir").value.trim(),
          persistWrites: !$("bootSnapshot").checked,
        });
      } catch (err) {
        setBootRunning(false);
        appendLineTo($("boot-terminal"), `[error] ${err}`);
      }
    });
    $("btn-boot-stop").addEventListener("click", () => goApp().StopTestVM());
    $("btn-boot-clear").addEventListener("click", () => { $("boot-terminal").textContent = ""; });

    $("btn-flash-img-refresh").addEventListener("click", refreshOutputImages);
    $("btn-flash-dev-refresh").addEventListener("click", refreshUSBDevices);
    $("btn-flash-browse").addEventListener("click", async () => {
      try {
        const picked = await goApp().BrowseImageFile("Select Flashable Image", "*.img;*.img.xz;*.img.gz;*.img.bz2");
        if (picked) {
          pickedFlashPath = picked;
          addPickedImage("flashImageSelect", picked);
          updateFlashButton();
        }
      } catch (err) {
        appendLineTo($("flash-terminal"), `[error] Browse failed: ${err}`);
      }
    });
    $("btn-flash-start").addEventListener("click", async () => {
      if (flashRunning) return;
      $("flash-summary").hidden = true;
      setFlashRunning(true);
      try {
        await goApp().StartFlash({
          imagePath: $("flashImageSelect").value,
          devicePath: $("flashDeviceSelect").value,
          confirmed: $("flashConfirm").checked,
        });
      } catch (err) {
        setFlashRunning(false);
        appendLineTo($("flash-terminal"), `[error] ${err}`);
      }
    });
    $("btn-flash-stop").addEventListener("click", () => goApp().StopFlash());
    $("btn-flash-clear").addEventListener("click", () => { $("flash-terminal").textContent = ""; });
  }

  async function init() {
    if (!goApp() || !rt()) {
      appendLineTo($("terminal"), "[ui] Waiting for Wails runtime...");
      return;
    }
    bindEvents();
    try {
      const [cfg, pf, status] = await Promise.all([
        goApp().DefaultConfig(),
        goApp().Preflight(),
        goApp().GetStatus(),
      ]);
      await refreshFlavors(cfg.localRepoPath, cfg.flavors);
      applyForm(cfg);
      renderPreflight(pf);
      setBuildRunning(status.running, status.action);
      refreshOutputImages();
      refreshUSBDevices();
    } catch (err) {
      appendLineTo($("terminal"), `[error] Initialization failed: ${err}`);
    }
  }

  window.addEventListener("DOMContentLoaded", init);
})();
