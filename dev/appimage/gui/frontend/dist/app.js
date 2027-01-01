(() => {
  const goApp = () => window.go && window.go.main && window.go.main.App;
  const rt = () => window.runtime;
  const $ = (id) => document.getElementById(id);
  const maxLines = 4000;

  let usbDevices = [];
  let bootableDisks = [];
  let flashRunning = false;
  let bootRunning = false;
  let convertRunning = false;
  let convertPending = false;
  let qemuFound = true;
  let qemuImgFound = true;
  let qemuInstallHint = "";
  let swtpmAvailable = false;
  let bridgeHelperPath = "";
  let buildRunning = false;
  let buildStopping = false;
  let cleanRunning = false;
  let stage0Action = "";
  let cachedChroots = [];
  let cachedStage0Images = [];
  let lastCleanupUsage = null;
  let lastCleanupUsageKey = "";
  let knownFlavors = [];
  let knownVariants = [];
  let extraPackagesByFlavor = {};
  let loadedExtraSections = null;
  let sessionSaveTimer = null;
  let sessionInitialized = false;
  let imagerOptions = null;
  let seederOptions = null;
  let defaultBlReqId = 0;
  let uncheckedCleanChroots = new Set();
  let uncheckedCleanImages = new Set();
  let pickedBootPath = "";
  let pickedFlashPath = "";
  let imgReqId = 0;
  let usbReqId = 0;
  let flavorReqId = 0;
  let variantReqId = 0;
  let customProfileReqId = 0;
  const RESOURCE_REFRESH_INTERVAL_MS = 60 * 1000;
  let preflightReqId = 0;
  let preflightInFlight = false;
  let usageReqId = 0;
  let usageInFlightCount = 0;
  let resourceRefreshTimer = null;
  let cacheEpoch = 0;
  let chrootReqId = 0;
  let defaultDiskSizeGiB = 300;
  let defaultVMMemoryGiB = 8;
  let defaultVMCPUs = 4;
  let defaultBootMemoryGiB = 4;
  let defaultBootCPUs = 4;
  let hostLimits = { ramGiB: 0, availRamGiB: 0, hasAvailRam: false, cpus: 0 };
  let hostCPUFlags = { known: false, avx2: false, avx512f: false };
  let pendingFlagsConflict = null;
  let flagsModalBusy = false;
  let systemThemeOverride = "";
  let themeEventReceived = false;
  const lightMedia = window.matchMedia("(prefers-color-scheme: light)");

  function applyTheme(scheme) {
    systemThemeOverride = (scheme === "dark" || scheme === "light") ? scheme : "";
    const resolved = systemThemeOverride || (lightMedia.matches ? "light" : "dark");
    document.documentElement.dataset.theme = resolved;
    document.documentElement.style.colorScheme = resolved;
  }
  applyTheme("");

  function setHostLimits(pf) {
    hostLimits = {
      ramGiB: (pf && pf.hostRAMGiB) || 0,
      availRamGiB: (pf && pf.hostAvailRAMGiB) || 0,
      hasAvailRam: !!(pf && pf.hostHasAvailRAM),
      cpus: (pf && pf.hostCPUs) || 0,
    };
  }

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

  async function copyText(text, logEl, label) {
    try {
      if (rt() && rt().ClipboardSetText) {
        await rt().ClipboardSetText(text);
      } else {
        await navigator.clipboard.writeText(text);
      }
      appendLineTo(logEl, `[ui] ${label} copied to clipboard.`);
      return true;
    } catch (err) {
      appendLineTo(logEl, `[error] Copy failed: ${err}`);
      return false;
    }
  }

  const COMPRESSED_RAW_EXTS = [".img.zst", ".img.zstd", ".img.xz", ".img.gz", ".img.bz2"];
  const FLASH_FILE_FILTER = ["*.img", ...COMPRESSED_RAW_EXTS.map((e) => `*${e}`)].join(";");
  const BOOT_FILE_FILTER = `*.qcow2;${FLASH_FILE_FILTER}`;

  function isCompressedBootImage(path) {
    return COMPRESSED_RAW_EXTS.some((ext) => path.endsWith(ext));
  }

  function isFlashableArtifact(name) {
    return isCompressedBootImage(name) || name.endsWith(".img");
  }

  function isBootableArtifact(name) {
    return name.endsWith(".qcow2") || isFlashableArtifact(name);
  }

  function syncOutputDirLabels() {
    const dir = $("outputDir").value.trim();
    const display = dir || "(not set)";
    for (const id of ["boot-output-dir", "flash-output-dir"]) {
      const el = $(id);
      if (el) {
        el.textContent = display;
        el.title = display;
      }
    }
    for (const id of ["btn-open-output-sidebar", "btn-open-output-build", "btn-boot-open-output", "btn-flash-open-output"]) {
      const btn = $(id);
      if (btn) btn.disabled = !dir;
    }
  }

  async function openOutputDir(logEl, dirOverride) {
    const dir = (dirOverride !== undefined ? dirOverride : $("outputDir").value).trim();
    if (!dir) {
      appendLineTo(logEl, "[error] Output Dir is empty.");
      return;
    }
    try {
      await goApp().OpenDirectory(dir);
    } catch (err) {
      appendLineTo(logEl, `[error] Open folder failed: ${err}`);
    }
  }

  async function openLogFile(logEl, logPath) {
    if (!logPath) return;
    try {
      await goApp().OpenLogFile(logPath);
    } catch (err) {
      appendLineTo(logEl, `[error] Open log failed: ${err}`);
    }
  }

  function parseIntOr(id, fallback) {
    const n = parseInt($(id).value, 10);
    return Number.isNaN(n) ? fallback : n;
  }

  function readStrictKnobInt(id, invalidVal, rejectZero = false) {
    const n = parseStrictInt($(id));
    return Number.isInteger(n) && (!rejectZero || n > 0) ? n : invalidVal;
  }

  function readForm() {
    const flavors = currentFlavorSelection() || [];
    const variantSel = collectVariantSelection();
    return {
      subcommand: $("subcommand").value,
      flavors,
      onlyVariants: variantSel.onlyVariants,
      skipVariants: variantSel.skipVariants,
      imagesUseLocalOstree: $("imagesOstreeSource") ? $("imagesOstreeSource").value !== "remote" : true,
      includeFullBranches: $("includeFullBranches") ? $("includeFullBranches").checked : false,
      resume: $("resume").checked,
      forceSeeds: $("forceSeeds").checked,
      forceRelease: $("forceRelease").checked,
      forceImages: $("forceImages").checked,
      skipImages: $("skipImages").checked,
      verbose: $("verbose").checked,
      seederFsSync: $("seederFsSync").checked,
      commonFlags: $("commonFlags").value.trim(),
      extraUse: $("extraUse").value.trim(),
      cpuFlagsX86: $("cpuFlagsX86").value.trim(),
      makeOpts: $("makeOpts").value.trim(),
      portageFeatures: $("portageFeatures").value.trim(),
      extraPackages: collectExtraPackages(),
      gitRepo: $("gitRepo").value.trim(),
      gitBranch: $("gitBranch").value.trim(),
      localRepoPath: $("localRepoPath").value.trim(),
      privateKeysDir: $("privateKeysDir").value.trim(),
      enableGpg: $("enableGpg").checked,
      ostreeRemoteUrl: $("ostreeRemoteUrl") ? $("ostreeRemoteUrl").value.trim() : "",
      generateStaticDeltas: $("generateStaticDeltas") ? $("generateStaticDeltas").checked : false,
      bootloader: $("bootloader").value,
      bootFilesystemType: $("bootFilesystemType").value,
      imageSize: $("imageSize").value.trim(),
      createQcow2: $("createQcow2").checked,
      imageTests: $("imageTests").checked,
      encryption: $("encryption").checked,
      encryptionKey: $("encryptionKey").value,
      customDir: $("customDir").value.trim(),
      customHostname: $("customHostname").value.trim(),
      customKargs: $("customKargs").value.trim(),
      customFlatpakMode: $("customFlatpakMode").value,
      customFlatpaks: $("customFlatpaks").value.trim(),
      vmMemoryGiB: readStrictKnobInt("vmMemoryGiB", 0),
      vmCPUs: readStrictKnobInt("vmCPUs", 0),
      bootMemoryGiB: readStrictKnobInt("bootMemoryGiB", -1, true),
      bootCPUs: readStrictKnobInt("bootCPUs", -1, true),
      bootDisplayMode: $("bootDisplayMode").value,
      bootGPUModel: $("bootGpuModel").value,
      bootNetworkMode: $("bootNetworkMode").value,
      bootBridgeName: $("bootBridgeName").value.trim(),
      bootAudioBackend: $("bootAudioBackend").value,
      bootSharedDir: $("bootSharedDir").value.trim(),
      bootUSBTablet: $("bootUsbTablet").checked,
      bootEnableTPM: $("bootEnableTPM").checked,
      bootUseKVM: $("bootUseKVM").checked,
      bootSSHPort: readStrictKnobInt("bootSSHPort", -1),
      bootPersistWrites: !$("bootSnapshot").checked,
      diskSizeGiB: parseIntOr("diskSizeGiB", defaultDiskSizeGiB),
      diskCacheMode: $("unsafeDiskCache").checked ? "unsafe" : "writeback",
      useKVM: $("useKVM").checked,
      cacheDir: $("cacheDir").value.trim(),
      outputDir: $("outputDir").value.trim(),
      extraSections: loadedExtraSections || undefined,
    };
  }

  function saveSessionNow() {
    if (!sessionInitialized || !goApp() || !goApp().SaveSessionConfig) return;
    goApp().SaveSessionConfig(readForm()).catch(() => {});
  }

  function scheduleSessionSave() {
    if (!sessionInitialized) return;
    if (sessionSaveTimer !== null) clearTimeout(sessionSaveTimer);
    sessionSaveTimer = setTimeout(() => {
      sessionSaveTimer = null;
      saveSessionNow();
    }, 400);
  }

  function collectExtraPackages() {
    saveCurrentExtraPkgInput();
    const out = {};
    for (const [flavor, raw] of Object.entries(extraPackagesByFlavor)) {
      const normalized = String(raw || "").trim().replace(/\s+/g, " ");
      if (normalized) out[flavor] = normalized;
    }
    return out;
  }

  function saveCurrentExtraPkgInput() {
    const sel = $("extraPkgFlavor");
    const area = $("extraPkgInput");
    if (!sel || !area || !sel.value) return;
    const normalized = area.value.trim().replace(/\s+/g, " ");
    if (normalized) extraPackagesByFlavor[sel.value] = normalized;
    else delete extraPackagesByFlavor[sel.value];
  }

  function renderExtraPkgSummary() {
    const el = $("extraPkgSummary");
    if (!el) return;
    const entries = Object.entries(extraPackagesByFlavor)
      .filter(([, v]) => String(v || "").trim() !== "")
      .sort(([a], [b]) => a.localeCompare(b));
    if (entries.length === 0) {
      el.textContent = "No extra packages configured.";
      return;
    }
    el.textContent = "Configured: " + entries.map(([f, v]) => `${f} (${v.trim().split(/\s+/).length})`).join(", ");
  }

  function renderExtraPkgFlavors() {
    const sel = $("extraPkgFlavor");
    const area = $("extraPkgInput");
    if (!sel || !area) return;
    const prev = sel.value;
    const all = Array.from(new Set([
      ...knownFlavors,
      ...Object.keys(extraPackagesByFlavor).filter((f) => String(extraPackagesByFlavor[f] || "").trim() !== ""),
    ]));
    sel.textContent = "";
    if (all.length === 0) {
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = "No flavors discovered";
      sel.appendChild(opt);
      area.value = "";
      renderExtraPkgSummary();
      return;
    }
    for (const f of all) {
      const opt = document.createElement("option");
      opt.value = f;
      opt.textContent = f;
      sel.appendChild(opt);
    }
    sel.value = prev && all.includes(prev) ? prev : all[0];
    area.value = extraPackagesByFlavor[sel.value] || "";
    renderExtraPkgSummary();
  }

  function syncCommonFlagsPreset() {
    const sel = $("commonFlagsPreset");
    const inp = $("commonFlags");
    if (!sel || !inp) return;
    const cur = inp.value.trim();
    const match = Array.from(sel.options).some((o) => o.value && o.value === cur);
    sel.value = match ? cur : "";
  }

  function populateCommonFlagsPresets(opts) {
    const sel = $("commonFlagsPreset");
    if (!sel || !opts || !Array.isArray(opts.commonFlagsPresets)) return;
    sel.textContent = "";
    const customOpt = document.createElement("option");
    customOpt.value = "";
    customOpt.textContent = "Default / Custom";
    sel.appendChild(customOpt);
    for (const p of opts.commonFlagsPresets) {
      if (!p || !p.flags) continue;
      const opt = document.createElement("option");
      opt.value = p.flags;
      opt.textContent = p.label || p.id || p.flags;
      sel.appendChild(opt);
    }
    syncCommonFlagsPreset();
    syncCompileFlagsHint();
  }

  function syncCompileFlagsHint() {
    const el = $("compileFlagsHint");
    const inp = $("commonFlags");
    if (!el || !inp) return;
    const raw = inp.value.trim();
    const notes = [];
    let isWarn = false;
    const hasTok = (tok) => raw.split(/\s+/).includes(tok);
    if (hasTok("-march=x86-64-v4") && hostCPUFlags.known && !hostCPUFlags.avx512f) {
      notes.push("Host CPU lacks AVX-512F; -march=x86-64-v4 binaries will crash with SIGILL.");
      isWarn = true;
    } else if (hasTok("-march=x86-64-v3") && hostCPUFlags.known && !hostCPUFlags.avx2) {
      notes.push("Host CPU lacks AVX2; -march=x86-64-v3 binaries will crash with SIGILL.");
      isWarn = true;
    }
    if (hasTok("-march=native")) {
      if ($("useKVM") && !$("useKVM").checked) {
        notes.push("-march=native with KVM off compiles for QEMU's emulated CPU, not your host CPU.");
        isWarn = true;
      } else {
        notes.push("Images built with -march=native may not boot on older CPUs.");
      }
    }
    if (notes.length === 0) {
      el.hidden = true;
      el.textContent = "";
      el.classList.remove("low-space");
      return;
    }
    el.hidden = false;
    el.textContent = notes.join(" ");
    el.classList.toggle("low-space", isWarn);
  }

  function closeFlagsConflictModal(restoreFocus = false) {
    const modal = $("flags-conflict-modal");
    if (modal) modal.hidden = true;
    pendingFlagsConflict = null;
    flagsModalBusy = false;
    if ($("btn-flags-revert")) $("btn-flags-revert").disabled = false;
    if ($("btn-flags-clean-build")) {
      $("btn-flags-clean-build").disabled = false;
      $("btn-flags-clean-build").textContent = "Clean Artifacts & Start Afresh";
    }
    if ($("flags-modal-error")) {
      $("flags-modal-error").hidden = true;
      $("flags-modal-error").textContent = "";
    }
    if (restoreFocus && $("btn-build") && !$("btn-build").disabled) {
      $("btn-build").focus();
    }
  }

  function openFlagsConflictModal(cfg, conflict) {
    const modal = $("flags-conflict-modal");
    if (!modal) return;
    pendingFlagsConflict = { cfg, conflict };
    const changed = $("flags-modal-changed");
    if (changed) {
      const fields = Array.isArray(conflict.changedFields) && conflict.changedFields.length > 0
        ? conflict.changedFields.join(", ")
        : "compile settings";
      changed.textContent = `Changed: ${fields}.`;
    }
    const list = $("flags-modal-cleanup-list");
    if (list) {
      list.textContent = "";
      if (conflict.workspaceExists) {
        const li = document.createElement("li");
        li.textContent = "Stage 0 workspace.img (chroots, releases, OSTree, internal binpkgs)";
        list.appendChild(li);
      }
      if (conflict.hostBinpkgsCount > 0) {
        const li = document.createElement("li");
        li.textContent = `Host binpkgs: ${conflict.hostBinpkgsPath} (${conflict.hostBinpkgsCount} files, ${formatBytes(conflict.hostBinpkgsBytes)})`;
        list.appendChild(li);
      }
    }
    modal.hidden = false;
    if ($("btn-flags-revert")) $("btn-flags-revert").focus();
  }

  function applyCompileSettings(cs) {
    const s = cs || {};
    $("commonFlags").value = s.commonFlags || "";
    syncCommonFlagsPreset();
    $("extraUse").value = s.extraUse || "";
    $("cpuFlagsX86").value = s.cpuFlagsX86 || "";
    $("portageFeatures").value = s.portageFeatures || "";
    extraPackagesByFlavor = {};
    if (s.extraPackages && typeof s.extraPackages === "object") {
      for (const [k, v] of Object.entries(s.extraPackages)) {
        if (String(v || "").trim() !== "") extraPackagesByFlavor[k] = String(v).trim();
      }
    }
    renderExtraPkgFlavors();
    syncCompileFlagsHint();
  }

  function syncStageFlags() {
    const sub = $("subcommand").value;
    const allowSeed = sub === "all" || sub === "seeds";
    const allowImages = sub === "images" || (sub === "all" && !$("skipImages").checked);
    for (const el of document.querySelectorAll("#flavors input")) el.disabled = false;
    if ($("imagesOptionsBox")) $("imagesOptionsBox").hidden = sub !== "images";
    $("resume").disabled = !allowSeed;
    $("forceSeeds").disabled = !allowSeed;
    $("seederFsSync").disabled = !allowSeed;
    for (const id of ["commonFlagsPreset", "commonFlags", "extraUse", "cpuFlagsX86", "makeOpts", "portageFeatures", "extraPkgFlavor", "extraPkgInput"]) {
      if ($(id)) $(id).disabled = !allowSeed;
    }
    if ($("extraPkgFlavor") && !$("extraPkgFlavor").value && $("extraPkgInput")) {
      $("extraPkgInput").disabled = true;
    }
    for (const id of ["customDir", "btn-custom-dir-browse", "customHostname", "customFlatpakMode", "customKargs", "customFlatpaks"]) {
      if ($(id)) $(id).disabled = !allowImages;
    }
    $("forceRelease").disabled = sub !== "all";
    $("forceImages").disabled = sub !== "all";
    $("skipImages").disabled = sub !== "all";
    syncVariantChips();
  }

  function syncVariantChips() {
    const sub = $("subcommand").value;
    const allowVariants = sub === "all" || sub === "releases" || sub === "images";
    const checkedFlavors = new Set(Array.from(document.querySelectorAll("#flavors input:checked")).map((el) => el.value));
    const variantOnly = sub === "images" || (sub === "releases" && checkedFlavors.size === 0);
    for (const el of document.querySelectorAll("#variants input")) {
      const base = el.dataset.baseSeeder || "";
      const baseOk = variantOnly || checkedFlavors.has(base);
      el.disabled = !allowVariants || !baseOk;
      const chip = el.closest(".chip");
      if (chip) chip.classList.toggle("is-disabled", el.disabled);
      if (!allowVariants) {
        el.title = "Variants apply only to Full Pipeline, Releases only, or Images only.";
      } else if (!baseOk) {
        el.title = `Select base flavor ${base} to include this variant`;
      } else {
        el.title = `Base flavor: ${base}`;
      }
      if (chip) chip.title = el.title;
    }
  }

  function collectVariantSelection() {
    if (knownVariants.length === 0) return { onlyVariants: [], skipVariants: [] };
    const sub = $("subcommand").value;
    if (sub !== "all" && sub !== "releases" && sub !== "images") return { onlyVariants: [], skipVariants: [] };
    const checkedFlavors = new Set(Array.from(document.querySelectorAll("#flavors input:checked")).map((el) => el.value));
    const inputs = Array.from(document.querySelectorAll("#variants input"));
    if ((sub === "releases" || sub === "images") && checkedFlavors.size === 0) {
      return {
        onlyVariants: inputs.filter((el) => el.checked).map((el) => el.value),
        skipVariants: [],
      };
    }
    if (sub === "images") {
      return {
        onlyVariants: [],
        skipVariants: inputs.filter((el) => !el.checked).map((el) => el.value),
      };
    }
    const skipVariants = [];
    for (const el of inputs) {
      if (checkedFlavors.has(el.dataset.baseSeeder || "") && !el.checked) {
        skipVariants.push(el.value);
      }
    }
    return { onlyVariants: [], skipVariants };
  }

  function renderVariants(variants, onlyList, skipList) {
    const field = $("variantsField");
    const container = $("variants");
    if (!field || !container) return;
    container.textContent = "";
    const list = Array.isArray(variants) ? variants.filter((v) => v && v.name) : [];
    knownVariants = list;
    if (list.length === 0) {
      field.hidden = true;
      return;
    }
    const onlySet = new Set(Array.isArray(onlyList) ? onlyList : []);
    const skipSet = new Set(Array.isArray(skipList) ? skipList : []);
    for (const v of list) {
      const label = document.createElement("label");
      label.className = "chip";
      const input = document.createElement("input");
      input.type = "checkbox";
      input.value = v.name;
      input.dataset.baseSeeder = v.baseSeeder || "";
      if (onlySet.size > 0) {
        input.checked = onlySet.has(v.name) && !skipSet.has(v.name);
      } else {
        input.checked = !skipSet.has(v.name);
      }
      label.appendChild(input);
      label.appendChild(document.createTextNode(" " + v.name));
      container.appendChild(label);
    }
    field.hidden = false;
    syncVariantChips();
  }

  async function refreshVariants(localRepoPath, onlyList, skipList) {
    if (!goApp() || !goApp().ListVariants) return;
    const reqId = ++variantReqId;
    try {
      const variants = await goApp().ListVariants(localRepoPath || "");
      if (reqId !== variantReqId) return;
      renderVariants(variants, onlyList, skipList);
    } catch (_) {
      // Keep existing variant chips on discovery error.
    }
  }

  async function inspectCustomProfile(dir) {
    const hint = $("customDirHint");
    if (!hint) return;
    const trimmed = String(dir || "").trim();
    if (!trimmed) {
      hint.hidden = true;
      hint.textContent = "";
      hint.classList.remove("low-space");
      return;
    }
    if (!goApp() || !goApp().InspectCustomProfile) return;
    const reqId = ++customProfileReqId;
    try {
      const sum = await goApp().InspectCustomProfile(trimmed);
      if (reqId !== customProfileReqId) return;
      if (!sum || !sum.valid) {
        hint.hidden = false;
        hint.textContent = (sum && sum.error) || "Invalid custom profile directory.";
        hint.classList.add("low-space");
        return;
      }
      const parts = [];
      if (sum.hasUsr) parts.push("usr/");
      if (sum.hasOpt) parts.push("opt/");
      if (sum.hasEtc) parts.push("etc/");
      if (sum.hostname) parts.push(`hostname=${sum.hostname}`);
      if (Array.isArray(sum.kargs) && sum.kargs.length > 0) parts.push(`${sum.kargs.length} karg(s)`);
      if (sum.flatpakCount > 0) parts.push(`${sum.flatpakCount} flatpak(s) (${sum.flatpakMode || "bundle"})`);
      hint.hidden = false;
      hint.textContent = parts.length > 0 ? `Detected: ${parts.join(", ")}` : "Valid empty profile directory.";
      hint.classList.remove("low-space");
    } catch (err) {
      if (reqId !== customProfileReqId) return;
      hint.hidden = false;
      hint.textContent = `Inspect failed: ${err}`;
      hint.classList.add("low-space");
    }
  }

  function renderChrootSelect() {
    const sel = $("chrootSelect");
    if (!sel) return;
    const prev = sel.value;
    sel.textContent = "";
    const chroots = Array.isArray(cachedChroots) ? cachedChroots : [];
    const flavors = Array.isArray(knownFlavors) ? knownFlavors : [];
    const showLiveFlavors = buildRunning && stage0Action === "build" && flavors.length > 0;
    if (chroots.length === 0 && !showLiveFlavors) {
      const opt = document.createElement("option");
      opt.value = "";
      opt.textContent = "No built chroots — run a build or click Refresh";
      sel.appendChild(opt);
      renderCleanSubLists();
      syncStage0Controls();
      return;
    }
    if (chroots.length > 0) {
      const group = document.createElement("optgroup");
      group.label = "Workspace Chroots";
      for (const c of chroots) {
        const opt = document.createElement("option");
        opt.value = c.name;
        opt.textContent = c.status ? `${c.name} (${c.status})` : c.name;
        group.appendChild(opt);
      }
      sel.appendChild(group);
    }
    if (showLiveFlavors) {
      const group = document.createElement("optgroup");
      group.label = "Flavors (live build)";
      for (const f of flavors) {
        const opt = document.createElement("option");
        opt.value = f;
        opt.textContent = f;
        group.appendChild(opt);
      }
      sel.appendChild(group);
    }
    if (prev && Array.from(sel.options).some((o) => o.value === prev)) sel.value = prev;
    renderCleanSubLists();
    syncStage0Controls();
  }

  function renderCleanSubList(containerId, items, uncheckedSet, itemClass, emptyHint, formatLabel) {
    const container = $(containerId);
    if (!container) return;
    container.textContent = "";
    const list = Array.isArray(items) ? items : [];
    const activeNames = new Set(list.map((item) => item.name));
    for (const name of Array.from(uncheckedSet)) {
      if (!activeNames.has(name)) uncheckedSet.delete(name);
    }
    if (list.length === 0) {
      const hint = document.createElement("span");
      hint.className = "hint";
      hint.style.marginBottom = "0";
      hint.textContent = emptyHint;
      container.appendChild(hint);
      return;
    }
    for (const item of list) {
      const label = document.createElement("label");
      label.className = "chip";
      const input = document.createElement("input");
      input.type = "checkbox";
      input.className = itemClass;
      input.value = item.name;
      input.checked = !uncheckedSet.has(item.name);
      input.addEventListener("change", () => {
        if (input.checked) uncheckedSet.delete(item.name);
        else uncheckedSet.add(item.name);
        syncStage0Controls();
      });
      label.appendChild(input);
      label.appendChild(document.createTextNode(" " + formatLabel(item)));
      container.appendChild(label);
    }
  }

  function renderCleanSubLists() {
    renderCleanSubList(
      "clean-chroots-list",
      cachedChroots,
      uncheckedCleanChroots,
      "clean-chroot-item",
      "No cached chroots yet — cleans all under out/seeder/chroots (click Refresh to inspect workspace.img).",
      (c) => (c.status ? `${c.name} (${c.status})` : c.name),
    );
    renderCleanSubList(
      "clean-images-list",
      cachedStage0Images,
      uncheckedCleanImages,
      "clean-image-item",
      "No cached staged images yet — cleans all under out/images (click Refresh to inspect workspace.img).",
      (img) => `${img.name} (${formatBytes(img.size || 0)})`,
    );
  }

  function resolveCleanSubSelection(targetValue, items, itemClass) {
    const el = document.querySelector(`.clean-target[value="${targetValue}"]`);
    if (!el || !el.checked) return { valid: true, items: [] };
    const list = Array.isArray(items) ? items : [];
    if (list.length === 0) return { valid: true, items: [] };
    const checked = Array.from(document.querySelectorAll(`.${itemClass}:checked`)).map((node) => node.value);
    if (checked.length === 0) return { valid: false, items: [] };
    return { valid: true, items: checked };
  }

  async function triggerWorkspaceRefresh(logEl) {
    if (buildRunning || cleanRunning) return;
    const reqId = ++chrootReqId;
    appendLineTo(logEl, "[ui] Refreshing workspace chroots and staged images from workspace.img...");
    try {
      const cacheDir = $("cacheDir").value.trim();
      const chroots = await goApp().RefreshChroots(readForm());
      const images = goApp().ListStage0Images ? await goApp().ListStage0Images(cacheDir) : [];
      if (reqId !== chrootReqId) return;
      cachedChroots = Array.isArray(chroots) ? chroots : [];
      cachedStage0Images = Array.isArray(images) ? images : [];
      renderChrootSelect();
      appendLineTo(logEl, `[ui] Found ${cachedChroots.length} workspace chroot(s) and ${cachedStage0Images.length} staged image(s).`);
      refreshCleanupUsage();
    } catch (err) {
      if (reqId !== chrootReqId) return;
      appendLineTo(logEl, `[error] Refresh workspace failed: ${err}`);
    }
  }

  function resetWorkspaceCacheState() {
    ++chrootReqId;
    ++usageReqId;
    ++cacheEpoch;
    uncheckedCleanChroots.clear();
    uncheckedCleanImages.clear();
    cachedChroots = [];
    cachedStage0Images = [];
    lastCleanupUsage = null;
    lastCleanupUsageKey = "";
    renderChrootSelect();
  }

  async function refreshWorkspaceCaches() {
    if (!goApp() || !goApp().ListChroots) return;
    const reqId = ++chrootReqId;
    const cacheDir = $("cacheDir").value.trim();
    try {
      const [chroots, images] = await Promise.all([
        goApp().ListChroots(cacheDir),
        goApp().ListStage0Images ? goApp().ListStage0Images(cacheDir) : Promise.resolve([]),
      ]);
      if (reqId !== chrootReqId) return;
      cachedChroots = Array.isArray(chroots) ? chroots : [];
      cachedStage0Images = Array.isArray(images) ? images : [];
      renderChrootSelect();
    } catch (_) {
      // Keep existing cached entries on error.
    }
  }

  function currentFlavorSelection() {
    const inputs = Array.from(document.querySelectorAll("#flavors input"));
    if (inputs.length === 0) return null;
    return inputs.filter((el) => el.checked).map((el) => el.value);
  }

  function shouldCheckFlavor(flavor, selectedSet, subcommand, onlyVariants) {
    if (selectedSet.size > 0) return selectedSet.has(flavor);
    if ((subcommand === "releases" || subcommand === "images") && Array.isArray(onlyVariants) && onlyVariants.length > 0) {
      return false;
    }
    return true;
  }

  function renderFlavors(flavors, selectedList, subcommand, onlyVariants) {
    const container = $("flavors");
    if (!container) return;
    container.textContent = "";
    const list = Array.isArray(flavors) && flavors.length > 0
      ? flavors
      : Array.from(new Set((Array.isArray(selectedList) ? selectedList : []).filter(Boolean)));
    knownFlavors = list;
    if (list.length === 0) {
      const hint = document.createElement("span");
      hint.className = "hint";
      hint.textContent = "No flavors discovered (select a Local Repo Path or load a config)";
      container.appendChild(hint);
      renderExtraPkgFlavors();
      renderChrootSelect();
      syncStageFlags();
      return;
    }
    const selected = new Set(selectedList || []);
    const effSub = subcommand || ($("subcommand") && $("subcommand").value) || "all";
    for (const f of list) {
      const label = document.createElement("label");
      label.className = "chip";
      const input = document.createElement("input");
      input.type = "checkbox";
      input.value = f;
      input.checked = shouldCheckFlavor(f, selected, effSub, onlyVariants);
      input.addEventListener("change", syncVariantChips);
      label.appendChild(input);
      label.appendChild(document.createTextNode(" " + f));
      container.appendChild(label);
    }
    renderExtraPkgFlavors();
    renderChrootSelect();
    syncStageFlags();
  }

  async function refreshFlavors(localRepoPath, selectedList, subcommand, onlyVariants) {
    if (!goApp() || !goApp().ListFlavors) return;
    const reqId = ++flavorReqId;
    try {
      const flavors = await goApp().ListFlavors(localRepoPath || "");
      if (reqId !== flavorReqId) return;
      let effectiveSelected = selectedList;
      if (effectiveSelected === undefined) {
        const prev = currentFlavorSelection();
        if (Array.isArray(prev) && Array.isArray(flavors) && prev.some((f) => flavors.includes(f))) {
          effectiveSelected = prev;
        }
      }
      renderFlavors(flavors, effectiveSelected, subcommand, onlyVariants);
    } catch (_) {
      // Keep existing flavor chips on discovery error.
    }
  }

  function allowedBootFilesystems(bootloader) {
    if (!imagerOptions) return [];
    const byBL = imagerOptions.bootFilesystemsByBootloader;
    const effective = bootloader || imagerOptions.defaultBootloader || "";
    if (effective && byBL && Array.isArray(byBL[effective])) {
      return byBL[effective];
    }
    return Array.isArray(imagerOptions.bootFilesystems) ? imagerOptions.bootFilesystems : [];
  }

  function syncBootFilesystemOptions(preferred) {
    const sel = $("bootFilesystemType");
    if (!sel || !imagerOptions) return;
    const desired = preferred !== undefined ? preferred : sel.value;
    const bl = $("bootloader").value;
    const effectiveBL = bl || imagerOptions.defaultBootloader || "default";
    const allowed = allowedBootFilesystems(bl);
    populateSelectOptions("bootFilesystemType", allowed, "Default (from matrixos.conf)");
    if (desired === "" || allowed.includes(desired)) {
      sel.value = desired;
    } else {
      const next = allowed[0] || "";
      sel.value = next;
      appendLineTo($("terminal"), `[warn] Boot FS '${desired}' is not supported by bootloader '${effectiveBL}'; switched to '${next || "default"}'.`);
    }
  }

  async function refreshDefaultBootloader(localRepoPath, preferredBootFs) {
    if (!imagerOptions || !goApp() || !goApp().GetDefaultBootloader) {
      syncBootFilesystemOptions(preferredBootFs);
      return;
    }
    const id = ++defaultBlReqId;
    try {
      const defBL = await goApp().GetDefaultBootloader(localRepoPath || "");
      if (id !== defaultBlReqId) return;
      if (defBL) imagerOptions.defaultBootloader = defBL;
    } catch (_) {
      if (id !== defaultBlReqId) return;
    }
    syncBootFilesystemOptions(preferredBootFs);
  }

  function populateSelectOptions(id, values, defaultLabel) {
    const sel = $(id);
    if (!sel) return;
    const prev = sel.value;
    sel.textContent = "";
    const defOpt = document.createElement("option");
    defOpt.value = "";
    defOpt.textContent = defaultLabel;
    sel.appendChild(defOpt);
    if (Array.isArray(values)) {
      for (const v of values) {
        if (!v) continue;
        const opt = document.createElement("option");
        opt.value = v;
        opt.textContent = v;
        sel.appendChild(opt);
      }
    }
    if (prev && Array.from(sel.options).some((o) => o.value === prev)) sel.value = prev;
  }

  function readInputBounds(el, fbMin, fbMax) {
    const min = parseInt(el && el.min, 10);
    const max = parseInt(el && el.max, 10);
    return {
      min: Number.isNaN(min) ? fbMin : min,
      max: Number.isNaN(max) ? fbMax : max,
    };
  }

  function syncVMKnob(rangeId, numId, capId, fallback, hostMax, fmtCap, warnFn, shrinkMax = true) {
    const rangeEl = $(rangeId);
    const numEl = $(numId);
    const capEl = $(capId);
    if (!rangeEl || !numEl) return;
    const { min: absMin, max: absMax } = readInputBounds(numEl, fallback, fallback);
    const strictVal = parseStrictInt(numEl);
    const invalidRaw = !Number.isInteger(strictVal) || strictVal < absMin || strictVal > absMax;
    const val = Number.isInteger(strictVal)
      ? Math.min(Math.max(strictVal, absMin), absMax)
      : Math.min(Math.max(fallback, absMin), absMax);
    const desiredMax = hostMax > 0 ? Math.min(Math.max(hostMax, val), absMax) : absMax;
    const curMax = parseInt(rangeEl.max, 10) || desiredMax;
    rangeEl.min = String(absMin);
    rangeEl.max = String(shrinkMax ? desiredMax : Math.max(curMax, desiredMax));
    rangeEl.value = String(val);
    if (capEl) {
      const capText = fmtCap();
      const warn = invalidRaw
        ? `Must be a whole number between ${absMin} and ${absMax}.`
        : (warnFn ? warnFn(val) : "");
      capEl.textContent = capText || (warn ? "!" : "");
      capEl.classList.toggle("low-space", warn !== "");
      capEl.title = warn;
    }
  }

  function syncVMKnobs(shrinkMax = true) {
    const ramBasis = hostLimits.hasAvailRam ? hostLimits.availRamGiB : hostLimits.ramGiB;
    const fmtRamCap = () => (hostLimits.hasAvailRam ? `/ ${hostLimits.availRamGiB}G free` : (hostLimits.ramGiB > 0 ? `/ ${hostLimits.ramGiB}G` : ""));
    const warnRam = (val) => ((hostLimits.hasAvailRam || ramBasis > 0) && val > ramBasis
      ? `Exceeds currently available host RAM (${ramBasis} GiB); host may swap or OOM.`
      : "");
    const fmtCpuCap = () => (hostLimits.cpus > 0 ? `/ ${hostLimits.cpus}` : "");
    const warnCpu = (val) => (hostLimits.cpus > 0 && val > hostLimits.cpus
      ? `Exceeds host CPU count (${hostLimits.cpus}).`
      : "");
    syncVMKnob("vmMemoryRange", "vmMemoryGiB", "vm-ram-cap", defaultVMMemoryGiB, hostLimits.ramGiB, fmtRamCap, warnRam, shrinkMax);
    syncVMKnob("vmCPUsRange", "vmCPUs", "vm-cpu-cap", defaultVMCPUs, hostLimits.cpus, fmtCpuCap, warnCpu, shrinkMax);
    syncVMKnob("bootMemoryRange", "bootMemoryGiB", "boot-ram-cap", defaultBootMemoryGiB, hostLimits.ramGiB, fmtRamCap, warnRam, shrinkMax);
    syncVMKnob("bootCPUsRange", "bootCPUs", "boot-cpu-cap", defaultBootCPUs, hostLimits.cpus, fmtCpuCap, warnCpu, shrinkMax);
  }

  function applyForm(cfg) {
    const sub = cfg.subcommand || "all";
    $("subcommand").value = sub;
    if ($("imagesOstreeSource")) $("imagesOstreeSource").value = cfg.imagesUseLocalOstree === false ? "remote" : "local";
    if ($("includeFullBranches")) $("includeFullBranches").checked = !!cfg.includeFullBranches;
    const selected = new Set(cfg.flavors || []);
    for (const el of document.querySelectorAll("#flavors input")) {
      el.checked = shouldCheckFlavor(el.value, selected, sub, cfg.onlyVariants);
    }
    $("resume").checked = !!cfg.resume;
    $("forceSeeds").checked = !!cfg.forceSeeds;
    $("forceRelease").checked = !!cfg.forceRelease;
    $("forceImages").checked = !!cfg.forceImages;
    $("skipImages").checked = !!cfg.skipImages;
    $("verbose").checked = !!cfg.verbose;
    $("seederFsSync").checked = !!cfg.seederFsSync;
    applyCompileSettings(cfg);
    $("makeOpts").value = cfg.makeOpts || "";
    $("gitRepo").value = cfg.gitRepo || "";
    $("gitBranch").value = cfg.gitBranch || "";
    $("localRepoPath").value = cfg.localRepoPath || "";
    $("privateKeysDir").value = cfg.privateKeysDir || "";
    $("enableGpg").checked = !!cfg.enableGpg;
    if ($("ostreeRemoteUrl")) $("ostreeRemoteUrl").value = cfg.ostreeRemoteUrl || "";
    if ($("generateStaticDeltas")) $("generateStaticDeltas").checked = !!cfg.generateStaticDeltas;
    if (cfg.bootloader && imagerOptions && Array.isArray(imagerOptions.bootloaders) && !imagerOptions.bootloaders.includes(cfg.bootloader)) {
      appendLineTo($("terminal"), `[warn] Unknown bootloader '${cfg.bootloader}' in config; resetting to default.`);
      $("bootloader").value = "";
    } else {
      $("bootloader").value = cfg.bootloader || "";
    }
    refreshDefaultBootloader(cfg.localRepoPath || "", cfg.bootFilesystemType || "");
    $("imageSize").value = cfg.imageSize || "";
    $("createQcow2").checked = !!cfg.createQcow2;
    $("imageTests").checked = !!cfg.imageTests;
    $("encryption").checked = !!cfg.encryption;
    $("encryptionKey").value = cfg.encryptionKey || "";
    $("encKeyField").hidden = !cfg.encryption;
    $("customDir").value = cfg.customDir || "";
    $("customHostname").value = cfg.customHostname || "";
    $("customFlatpakMode").value = cfg.customFlatpakMode || "";
    $("customKargs").value = cfg.customKargs || "";
    $("customFlatpaks").value = cfg.customFlatpaks || "";
    inspectCustomProfile(cfg.customDir || "");
    renderVariants(knownVariants, cfg.onlyVariants, cfg.skipVariants);
    $("vmMemoryGiB").value = cfg.vmMemoryGiB || defaultVMMemoryGiB;
    $("vmCPUs").value = cfg.vmCPUs || defaultVMCPUs;
    $("bootMemoryGiB").value = cfg.bootMemoryGiB || defaultBootMemoryGiB;
    $("bootCPUs").value = cfg.bootCPUs || defaultBootCPUs;
    $("bootDisplayMode").value = cfg.bootDisplayMode || "graphical";
    $("bootGpuModel").value = cfg.bootGPUModel || "virtio-vga";
    $("bootNetworkMode").value = cfg.bootNetworkMode || "user";
    $("bootBridgeName").value = cfg.bootBridgeName || "virbr0";
    $("bootAudioBackend").value = cfg.bootAudioBackend || "none";
    $("bootSharedDir").value = cfg.bootSharedDir || "";
    $("bootUsbTablet").checked = cfg.bootUSBTablet !== false;
    $("bootEnableTPM").checked = !!cfg.bootEnableTPM;
    $("bootUseKVM").checked = cfg.bootUseKVM !== false;
    $("bootSSHPort").value = (cfg.bootSSHPort !== undefined && cfg.bootSSHPort !== null) ? String(cfg.bootSSHPort) : "2222";
    $("bootSnapshot").checked = !cfg.bootPersistWrites;
    loadedExtraSections = (cfg.extraSections && typeof cfg.extraSections === "object") ? cfg.extraSections : null;
    $("diskSizeGiB").value = cfg.diskSizeGiB || defaultDiskSizeGiB;
    $("unsafeDiskCache").checked = cfg.diskCacheMode === "unsafe";
    $("useKVM").checked = cfg.useKVM !== false;
    syncCompileFlagsHint();
    $("cacheDir").value = cfg.cacheDir || "";
    $("outputDir").value = cfg.outputDir || "";
    syncVMKnobs();
    syncBootControls();
    syncOutputDirLabels();
    syncStageFlags();
  }

  function renderPreflight(pf, shrinkMax = true) {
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
    if (typeof pf.qemuFound === "boolean") qemuFound = pf.qemuFound;
    if (typeof pf.qemuImgFound === "boolean") qemuImgFound = pf.qemuImgFound;
    qemuInstallHint = pf.qemuInstallHint || "";
    swtpmAvailable = !!pf.swtpmAvailable;
    bridgeHelperPath = pf.bridgeHelperPath || "";
    hostCPUFlags = {
      known: !!pf.hostCPUFlagsKnown,
      avx2: !!pf.hostHasAVX2,
      avx512f: !!pf.hostHasAVX512F,
    };
    syncCompileFlagsHint();
    syncStage0Controls();
    syncBootControls();
    setHostLimits(pf);
    const ramBadge = pf.hostRAMGiB > 0 && pf.hostHasAvailRAM
      ? `${pf.hostAvailRAMGiB}/${pf.hostRAMGiB} GiB RAM`
      : `${pf.hostRAMGiB} GiB RAM`;
    add(`${pf.hostCPUs} CPUs · ${ramBadge}`, "ok");
    syncVMKnobs(shrinkMax);

    const warnBox = $("warnings-box");
    lastPreflightWarnings = (pf.warnings && pf.warnings.slice()) || [];
    renderWarningsBox();

    const bootWarn = $("boot-qemu-warn");
    if (bootWarn) {
      if (!qemuFound) {
        const msg = (pf.warnings || []).find((w) => w.includes("qemu-system-x86_64") || w.includes("QEMU")) ||
          (qemuInstallHint ? `QEMU is not installed. Install it with: ${qemuInstallHint}` : "QEMU (qemu-system-x86_64) is not installed on your system.");
        bootWarn.hidden = false;
        bootWarn.textContent = msg;
      } else if (!qemuImgFound) {
        const msg = (pf.warnings || []).find((w) => w.includes("qemu-img")) ||
          (qemuInstallHint ? `qemu-img is not installed (Convert to QCOW2 disabled). Install it with: ${qemuInstallHint}` : "qemu-img is not installed (Convert to QCOW2 disabled).");
        bootWarn.hidden = false;
        bootWarn.textContent = msg;
      } else {
        bootWarn.hidden = true;
        bootWarn.textContent = "";
      }
    }
  }

  async function refreshPreflight(shrinkMax = true) {
    if (!goApp() || !goApp().Preflight || preflightInFlight) return;
    preflightInFlight = true;
    const reqId = ++preflightReqId;
    try {
      const pf = await goApp().Preflight();
      if (reqId !== preflightReqId || !pf) return;
      renderPreflight(pf, shrinkMax);
    } catch (_) {
      // Ignore transient background preflight refresh errors.
    } finally {
      if (reqId === preflightReqId) preflightInFlight = false;
    }
  }

  function selectedCleanTargets() {
    return Array.from(document.querySelectorAll(".clean-target:checked")).map((el) => el.value);
  }

  function syncStage0Controls() {
    const busy = buildRunning || cleanRunning;
    const missingHint = !qemuFound && qemuInstallHint ? `Install QEMU first: ${qemuInstallHint}` : "";
    $("btn-build").disabled = busy || !qemuFound;
    $("btn-check").disabled = busy || !qemuFound;
    $("btn-build").title = missingHint;
    $("btn-check").title = missingHint;
    $("btn-stop").disabled = !buildRunning;
    $("btn-stop").textContent = buildRunning && buildStopping ? "Force Stop" : "Stop";
    $("btn-clean-stop").disabled = !cleanRunning;
    $("btn-wipe-cache").disabled = busy;
    $("btn-chroot-refresh").disabled = busy;
    const chrootVal = $("chrootSelect") ? $("chrootSelect").value : "";
    const allowLiveOrIdleShell = !cleanRunning && (stage0Action === "build" || (qemuFound && !buildRunning));
    $("btn-open-shell").disabled = !(allowLiveOrIdleShell && chrootVal !== "");
    if ($("btn-stage0-shell")) $("btn-stage0-shell").disabled = !allowLiveOrIdleShell;
    const targets = selectedCleanTargets();
    const chrootsChecked = targets.includes("chroots");
    const imagesChecked = targets.includes("images");
    if ($("clean-chroots-box")) $("clean-chroots-box").hidden = !chrootsChecked;
    if ($("clean-images-box")) $("clean-images-box").hidden = !imagesChecked;
    for (const el of document.querySelectorAll(".clean-target, .clean-chroot-item, .clean-image-item")) el.disabled = busy;
    for (const id of [
      "btn-clean-chroots-refresh", "btn-clean-chroots-all", "btn-clean-chroots-none",
      "btn-clean-images-refresh", "btn-clean-images-all", "btn-clean-images-none",
      "btn-clean-select-ws", "btn-clean-clear-sel",
    ]) {
      if ($(id)) $(id).disabled = busy;
    }
    const chrootSel = resolveCleanSubSelection("chroots", cachedChroots, "clean-chroot-item");
    const imageSel = resolveCleanSubSelection("images", cachedStage0Images, "clean-image-item");
    $("btn-clean-start").disabled = busy || targets.length === 0 || !chrootSel.valid || !imageSel.valid;
    updateGrowWorkspaceButton();
  }

  function setBuildRunning(running, action) {
    if (action === "clean") {
      buildRunning = false;
      cleanRunning = running;
      stage0Action = running ? "clean" : "";
      $("run-state").textContent = running ? "Busy (Cleanup)" : "Idle";
      $("clean-state").textContent = running ? "Cleaning..." : "Idle";
    } else {
      buildRunning = running;
      stage0Action = running ? action : "";
      if (!running) {
        cleanRunning = false;
        buildStopping = false;
      }
      $("run-state").textContent = running ? (buildStopping ? "Stopping…" : `Running: ${action}`) : "Idle";
      $("clean-state").textContent = running ? `Busy (${action})` : "Idle";
    }
    renderChrootSelect();
  }

  function setCleanRunning(running) {
    cleanRunning = running;
    if (running) stage0Action = "clean";
    else if (!buildRunning) stage0Action = "";
    $("clean-state").textContent = running ? "Cleaning..." : "Idle";
    if (!buildRunning) {
      $("run-state").textContent = running ? "Busy (Cleanup)" : "Idle";
    }
    syncStage0Controls();
  }

  function isConvertibleImagePath(val) {
    return !!val && !isPhysicalDiskPath(val) && isFlashableArtifact(val);
  }

  function syncBootControls() {
    const busy = bootRunning || convertRunning || convertPending;
    const isSerial = $("bootDisplayMode").value === "serial";
    const isSpice = $("bootDisplayMode").value === "spice";
    const isUserNet = $("bootNetworkMode").value === "user";
    const isBridge = $("bootNetworkMode").value === "bridge";
    const missingHint = !qemuFound && qemuInstallHint ? `Install QEMU first: ${qemuInstallHint}` : "";
    $("btn-boot-start").disabled = busy || !qemuFound;
    $("btn-boot-start").title = missingHint;
    $("btn-boot-stop").disabled = !(bootRunning || convertRunning);
    $("btn-boot-stop").textContent = convertRunning ? "Stop" : "Stop VM";
    $("bootImageSelect").disabled = busy;
    $("bootDisplayMode").disabled = busy;
    $("bootGpuModel").disabled = busy || isSerial;
    $("bootNetworkMode").disabled = busy;
    $("bootBridgeField").hidden = !isBridge;
    $("bootBridgeName").disabled = busy || !isBridge;
    if ($("bootBridgeHint")) {
      $("bootBridgeHint").textContent = bridgeHelperPath
        ? `Helper detected: ${bridgeHelperPath} (ensure /etc/qemu/bridge.conf allows this bridge).`
        : "qemu-bridge-helper not detected; install it and allow this bridge in /etc/qemu/bridge.conf.";
    }
    const audioEl = $("bootAudioBackend");
    const spiceAudioOpt = audioEl ? audioEl.querySelector('option[value="spice"]') : null;
    if (spiceAudioOpt) spiceAudioOpt.disabled = !isSpice;
    if (audioEl && !isSpice && audioEl.value === "spice") audioEl.value = "none";
    if (audioEl) audioEl.disabled = busy;
    $("bootSharedDir").disabled = busy;
    if ($("btn-boot-shared-browse")) $("btn-boot-shared-browse").disabled = busy;
    $("bootUsbTablet").disabled = busy || isSerial;
    const tpmEl = $("bootEnableTPM");
    const tpmLbl = $("bootEnableTPMLabel");
    if (!swtpmAvailable) {
      tpmEl.checked = false;
      tpmEl.disabled = true;
      if (tpmLbl) tpmLbl.title = "swtpm is not installed on this host.";
    } else {
      tpmEl.disabled = busy;
      if (tpmLbl) tpmLbl.title = "";
    }
    $("bootMemoryRange").disabled = busy;
    $("bootMemoryGiB").disabled = busy;
    $("bootCPUsRange").disabled = busy;
    $("bootCPUs").disabled = busy;
    $("bootSSHPort").disabled = busy || !isUserNet;
    const serialBar = $("boot-serial-input-bar");
    if (serialBar) serialBar.hidden = !(bootRunning && isSerial);
    $("bootUseKVM").disabled = busy;
    $("btn-boot-refresh").disabled = busy;
    $("btn-boot-browse").disabled = busy;
    syncBootSnapshotControl();
    $("boot-state").textContent = convertRunning ? "Converting..." : (bootRunning ? "Running" : "Idle");
  }

  function setBootRunning(running) {
    bootRunning = running;
    syncBootControls();
  }

  function setConvertRunning(running) {
    convertRunning = running;
    syncBootControls();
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
    if (res.outputDir || res.logFile) {
      const actions = document.createElement("div");
      actions.className = "summary-actions";
      if (res.outputDir) {
        const openBtn = document.createElement("button");
        openBtn.type = "button";
        openBtn.className = "btn btn-small";
        openBtn.textContent = "Open Output Folder";
        openBtn.addEventListener("click", () => openOutputDir($("terminal"), res.outputDir));
        actions.appendChild(openBtn);
        const copyBtn = document.createElement("button");
        copyBtn.type = "button";
        copyBtn.className = "btn btn-small";
        copyBtn.textContent = "Copy Output Path";
        copyBtn.addEventListener("click", () => copyText(res.outputDir, $("terminal"), "Output path"));
        actions.appendChild(copyBtn);
      }
      if (res.logFile) {
        const logBtn = document.createElement("button");
        logBtn.type = "button";
        logBtn.className = "btn btn-small";
        logBtn.textContent = "Open Log";
        logBtn.addEventListener("click", () => openLogFile($("terminal"), res.logFile));
        actions.appendChild(logBtn);
      }
      body.appendChild(actions);
    }
    if (res.artifacts && res.artifacts.length > 0) {
      const ul = document.createElement("ul");
      ul.className = "artifact-list";
      for (const a of res.artifacts) {
        const li = document.createElement("li");
        const nameSpan = document.createElement("span");
        nameSpan.className = "artifact-name";
        nameSpan.textContent = a.name;
        nameSpan.title = a.path || a.name;
        const sizeSpan = document.createElement("span");
        sizeSpan.className = "artifact-size";
        sizeSpan.textContent = formatBytes(a.size);
        li.appendChild(nameSpan);
        li.appendChild(sizeSpan);
        if (a.path && (isBootableArtifact(a.name) || isFlashableArtifact(a.name))) {
          const itemActions = document.createElement("span");
          itemActions.className = "artifact-actions";
          if (isBootableArtifact(a.name)) {
            const bootBtn = document.createElement("button");
            bootBtn.type = "button";
            bootBtn.className = "btn btn-small";
            bootBtn.textContent = "Boot";
            bootBtn.addEventListener("click", () => {
              if (!bootRunning && !convertRunning && !convertPending) {
                pickedBootPath = a.path;
                addPickedImage("bootImageSelect", a.path);
                syncBootSnapshotControl();
              }
              switchTab("boot");
            });
            itemActions.appendChild(bootBtn);
          }
          if (isFlashableArtifact(a.name)) {
            const flashBtn = document.createElement("button");
            flashBtn.type = "button";
            flashBtn.className = "btn btn-small";
            flashBtn.textContent = "Flash";
            flashBtn.addEventListener("click", () => {
              if (!flashRunning) {
                pickedFlashPath = a.path;
                addPickedImage("flashImageSelect", a.path);
                updateFlashButton();
              }
              switchTab("flash");
            });
            itemActions.appendChild(flashBtn);
          }
          li.appendChild(itemActions);
        }
        ul.appendChild(li);
      }
      body.appendChild(ul);
    }
    refreshCleanupUsage();
    startResourceRefresh();
    if (res.success) {
      refreshOutputImages();
      refreshWorkspaceCaches();
    }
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
      group.label = "USB / EFI Drives (Read-Only Snapshot)";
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
    const busy = bootRunning || convertRunning || convertPending;
    const snap = $("bootSnapshot");
    const snapLabel = $("bootSnapshotLabel");
    const snapHint = $("bootSnapshotHint");
    const warn = $("boot-disk-warn");
    const val = $("bootImageSelect").value;
    const isDisk = isPhysicalDiskPath(val);
    const isCompressed = isCompressedBootImage(val);
    const lockSnap = isCompressed || isDisk;
    const lockReason = isDisk
      ? "Locked on for physical drives so a test VM cannot modify a host disk."
      : (isCompressed
        ? "Locked on for compressed images (decompressed to a temporary cache). Convert to QCOW2 or select an uncompressed .img to persist writes."
        : "");
    if (snap) {
      if (lockSnap) {
        snap.checked = true;
        snap.disabled = true;
      } else {
        snap.disabled = busy;
      }
    }
    if (snapLabel) {
      snapLabel.title = lockReason;
      snapLabel.classList.toggle("is-disabled", lockSnap || busy);
    }
    if (snapHint) {
      snapHint.hidden = !lockReason;
      snapHint.textContent = lockReason;
    }
    const convertible = isConvertibleImagePath(val);
    const canConvert = !busy && qemuImgFound && convertible;
    const convReason = !qemuImgFound
      ? (qemuInstallHint ? `Install qemu-img first: ${qemuInstallHint}` : "qemu-img is not installed on this host.")
      : (!convertible
        ? `Select a .img or compressed raw image (${COMPRESSED_RAW_EXTS.join(", ")}) to convert to QCOW2.`
        : "Apply zlib compression when converting to QCOW2 (smaller file, slower conversion).");
    const convBtn = $("btn-boot-convert");
    if (convBtn) {
      convBtn.disabled = !canConvert;
      convBtn.title = !canConvert && !busy ? convReason : "";
    }
    const compEl = $("convertCompress");
    if (compEl) compEl.disabled = !canConvert;
    const compLabel = $("convertCompressLabel");
    if (compLabel) {
      compLabel.classList.toggle("is-disabled", !canConvert);
      compLabel.title = !busy ? convReason : "";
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

  const GIB_BYTES = 1024 * 1024 * 1024;
  const LOW_WORKSPACE_FREE_BYTES = 20 * GIB_BYTES;

  function isWorkspaceFsSmaller(u) {
    return !!(u && (u.workspaceTotal || 0) > 0 && (u.workspaceVirtual || 0) > (u.workspaceTotal || 0) + GIB_BYTES);
  }

  function parseStrictInt(el) {
    const raw = el ? el.value.trim() : "";
    if (!/^[0-9]+$/.test(raw)) return NaN;
    return Number(raw);
  }

  function updateGrowWorkspaceButton() {
    const btn = $("btn-grow-workspace");
    if (!btn) return;
    const u = lastCleanupUsage;
    const { min, max } = readInputBounds($("diskSizeGiB"), 20, 2048);
    const diskGiB = parseStrictInt($("diskSizeGiB"));
    const busy = buildRunning || cleanRunning;
    if (!u || !u.workspaceExists) {
      btn.disabled = true;
      btn.textContent = "Grow Disk";
      btn.title = "workspace.img does not exist yet — it will be created at the configured Disk (GiB) size on first run";
      return;
    }
    if (!Number.isInteger(diskGiB) || diskGiB < min || diskGiB > max) {
      btn.disabled = true;
      btn.textContent = "Grow Disk";
      btn.title = `Disk (GiB) must be a whole number between ${min} and ${max}`;
      return;
    }
    const targetBytes = diskGiB * GIB_BYTES;
    const virt = u.workspaceVirtual || 0;
    if (targetBytes < virt) {
      btn.disabled = true;
      btn.textContent = "Grow Disk";
      btn.title = `Cannot shrink workspace.img (currently ${formatBytes(virt)})`;
      return;
    }
    if (targetBytes > virt) {
      btn.disabled = busy;
      btn.textContent = `Grow to ${diskGiB} GiB`;
      btn.title = `Grow workspace.img and its btrfs filesystem from ${formatBytes(virt)} to ${diskGiB} GiB`;
      return;
    }
    if (isWorkspaceFsSmaller(u)) {
      btn.disabled = busy;
      btn.textContent = "Resize FS";
      btn.title = `Expand the btrfs filesystem inside workspace.img to fill ${formatBytes(virt)}`;
      return;
    }
    btn.disabled = true;
    btn.textContent = "Grow Disk";
    btn.title = `Increase Disk (GiB) above ${Math.round(virt / GIB_BYTES)} GiB to grow workspace.img and its btrfs filesystem`;
  }

  function renderCacheTargetLabel(spanId, prefix, fallbackCode, path, count, bytes, errMsg) {
    const label = $(spanId);
    if (!label) return;
    label.textContent = "";
    label.title = errMsg ? (path ? `${path} (${errMsg})` : errMsg) : (path || "");
    label.appendChild(document.createTextNode(`${prefix} (`));
    const code = document.createElement("code");
    if (count > 0) {
      code.textContent = `${formatBytes(bytes || 0)} · ${count} file(s)${errMsg ? " · partial" : ""}`;
    } else if (errMsg) {
      code.textContent = "unavailable";
    } else {
      code.textContent = path ? "empty" : fallbackCode;
    }
    label.appendChild(code);
    label.appendChild(document.createTextNode(")"));
  }

  function cleanupUsageKey(cacheDir, outDir, localRepoPath) {
    return JSON.stringify([cacheDir || "", outDir || "", localRepoPath || ""]);
  }

  function applyCleanupUsage(u, key = lastCleanupUsageKey) {
    lastCleanupUsage = u || null;
    lastCleanupUsageKey = u ? key : "";
    const ws = formatWorkspaceFree(u);
    const usageWsEl = $("usage-workspace");
    usageWsEl.textContent = ws.freeText;
    usageWsEl.classList.toggle("low-space", ws.low);
    $("usage-workspace-sub").textContent = ws.subText;
    const hintEl = $("workspace-space-hint");
    if (hintEl) {
      hintEl.textContent = ws.hintText;
      hintEl.classList.toggle("low-space", ws.low);
    }
    $("usage-images").textContent = formatBytes((u && u.hostImagesBytes) || 0);
    $("usage-images-sub").textContent = `${(u && u.hostImagesCount) || 0} file(s) in Output Dir`;
    $("usage-logs").textContent = formatBytes((u && u.hostLogsBytes) || 0);
    $("usage-logs-sub").textContent = `${(u && u.hostLogsCount) || 0} log file(s)`;
    const bcLabel = $("clean-boot-cache-label");
    if (bcLabel) {
      bcLabel.textContent = "";
      bcLabel.appendChild(document.createTextNode("Decompressed boot image cache ("));
      const code = document.createElement("code");
      const bcCount = (u && u.bootCacheCount) || 0;
      const bcBytes = (u && u.bootCacheBytes) || 0;
      code.textContent = bcCount > 0
        ? `${formatBytes(bcBytes)} · ${bcCount} cached`
        : (bcBytes > 0 ? `${formatBytes(bcBytes)} · temp files` : "Cache Dir/boot-cache");
      bcLabel.appendChild(code);
      bcLabel.appendChild(document.createTextNode(")"));
    }
    renderCacheTargetLabel("clean-binpkgs-label", "Binary packages", "binpkgs", u && u.binpkgsPath, (u && u.binpkgsCount) || 0, (u && u.binpkgsBytes) || 0, u && u.binpkgsError);
    renderCacheTargetLabel("clean-distfiles-label", "Distfiles / distdir", "distfiles", u && u.distfilesPath, (u && u.distfilesCount) || 0, (u && u.distfilesBytes) || 0, u && u.distfilesError);
    renderCacheTargetLabel("clean-downloads-label", "Stage3 downloads", "downloads", u && u.downloadsPath, (u && u.downloadsCount) || 0, (u && u.downloadsBytes) || 0, u && u.downloadsError);
    updateGrowWorkspaceButton();
    return ws;
  }

  function formatWorkspaceFree(u) {
    if (!u || !u.workspaceExists) {
      const diskGiB = parseIntOr("diskSizeGiB", defaultDiskSizeGiB);
      return { exists: false, low: false, freeText: "None", subText: "workspace.img not created", hintText: `workspace.img: none (max ${diskGiB} GiB)` };
    }
    const free = Math.max(u.workspaceFree || 0, 0);
    const alloc = u.workspaceAllocated || 0;
    const virt = u.workspaceVirtual || 0;
    const total = u.workspaceTotal || virt;
    const exact = !!u.workspaceFreeExact;
    const prefix = exact ? "" : "~";
    const freeText = `${prefix}${formatBytes(free)} free`;
    const fsLabel = exact ? `${formatBytes(total)} fs` : (total < virt ? `${formatBytes(total)} fs (est.)` : `${formatBytes(virt)} virtual (est.)`);
    const virtExtra = isWorkspaceFsSmaller(u) ? ` / ${formatBytes(virt)} virtual` : "";
    return {
      exists: true,
      low: free < LOW_WORKSPACE_FREE_BYTES,
      freeText,
      subText: `${formatBytes(alloc)} on host · ${fsLabel}${virtExtra}`,
      hintText: `workspace.img: ${freeText} (${formatBytes(alloc)} on host / ${formatBytes(virt)})`,
    };
  }

  async function refreshCleanupUsage(silent = false) {
    if (!goApp() || !goApp().GetCleanupUsage) return;
    if (silent && usageInFlightCount > 0) return;
    const cacheDir = $("cacheDir").value.trim();
    const outDir = $("outputDir").value.trim();
    const localRepoPath = $("localRepoPath").value.trim();
    const key = cleanupUsageKey(cacheDir, outDir, localRepoPath);
    const reqId = ++usageReqId;
    usageInFlightCount++;
    try {
      const u = await goApp().GetCleanupUsage(cacheDir, outDir, localRepoPath);
      if (reqId !== usageReqId || !u) return;
      applyCleanupUsage(u, key);
    } catch (err) {
      if (reqId !== usageReqId) return;
      if (!silent) {
        appendLineTo($("clean-terminal"), `[error] Failed to inspect storage usage: ${err}`);
      }
    } finally {
      usageInFlightCount = Math.max(0, usageInFlightCount - 1);
    }
  }

  function refreshLiveResources() {
    if (document.hidden) return;
    refreshPreflight(false);
    if (document.activeElement !== $("cacheDir") && document.activeElement !== $("outputDir") && document.activeElement !== $("localRepoPath")) {
      refreshCleanupUsage(true);
    }
  }

  function stopResourceRefresh() {
    if (resourceRefreshTimer !== null) {
      clearInterval(resourceRefreshTimer);
      resourceRefreshTimer = null;
    }
  }

  function startResourceRefresh() {
    stopResourceRefresh();
    resourceRefreshTimer = setInterval(refreshLiveResources, RESOURCE_REFRESH_INTERVAL_MS);
  }

  function showCleanSummary(res) {
    const card = $("clean-summary");
    card.hidden = false;
    card.className = "card summary-card " + (res.success ? "ok" : "err");
    $("clean-summary-title").textContent = res.success ? "Cleanup complete" : "Cleanup failed";
    $("clean-summary-meta").textContent = res.duration || "";
    const body = $("clean-summary-body");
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
    if (res.targets && res.targets.length > 0) addLine("Targets: ", res.targets.join(", "));
    if (res.removedFiles > 0) addLine(`Removed ${res.removedFiles} host file(s) (${formatBytes(res.freedBytes || 0)}).`);
    if (res.logFile) {
      addLine("Log: ", res.logFile);
      const actions = document.createElement("div");
      actions.className = "summary-actions";
      const logBtn = document.createElement("button");
      logBtn.type = "button";
      logBtn.className = "btn btn-small";
      logBtn.textContent = "Open Log";
      logBtn.addEventListener("click", () => openLogFile($("clean-terminal"), res.logFile));
      actions.appendChild(logBtn);
      body.appendChild(actions);
    }
    refreshCleanupUsage();
    refreshOutputImages();
    refreshWorkspaceCaches();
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
    if (name === "cleanup") { refreshCleanupUsage(); refreshWorkspaceCaches(); }
  }

  function bindEvents() {
    for (const btn of document.querySelectorAll(".tab")) {
      btn.addEventListener("click", () => switchTab(btn.dataset.tab));
    }
    for (const btn of document.querySelectorAll("[data-close-summary]")) {
      btn.addEventListener("click", () => {
        const card = $(btn.getAttribute("data-close-summary"));
        if (card) card.hidden = true;
      });
    }

    if (rt()) {
      rt().EventsOn("terminal:line", (l) => appendLineTo($("terminal"), l, $("autoscroll").checked));
      rt().EventsOn("build:progress", updateBuildProgress);
      rt().EventsOn("run:status", (s) => {
        setBuildRunning(s.running, s.action);
        if (s.running && s.action === "build") {
          const sub = $("subcommand") ? $("subcommand").value : "all";
          const initial = sub === "releases" || sub === "images" ? sub : "seeds";
          updateBuildProgress({ stage: initial, detail: "" });
        }
        if (!s.running) hideBuildProgress();
      });
      rt().EventsOn("run:stopping", () => {
        if (buildRunning) {
          buildStopping = true;
          $("run-state").textContent = "Stopping…";
          syncStage0Controls();
        }
      });
      rt().EventsOn("run:complete", (res) => {
        showBuildSummary(res);
        notifyIfUnfocused(
          res.success ? `matrixOS ${res.action} complete` : `matrixOS ${res.action} failed`,
          res.error || res.duration || ""
        );
      });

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
        refreshCleanupUsage();
      });

      rt().EventsOn("convert:line", (l) => appendLineTo($("boot-terminal"), l));
      rt().EventsOn("convert:status", setConvertRunning);
      rt().EventsOn("convert:complete", (res) => {
        const card = $("boot-summary");
        card.hidden = false;
        if (res.cancelled) {
          card.className = "card summary-card";
          $("boot-summary-title").textContent = "QCOW2 conversion cancelled";
          $("boot-summary-meta").textContent = res.duration || "";
          $("boot-summary-body").textContent = "Conversion was cancelled before finalizing output.";
          return;
        }
        card.className = "card summary-card " + (res.success ? "ok" : "err");
        $("boot-summary-title").textContent = res.success ? "QCOW2 conversion complete" : "QCOW2 conversion failed";
        $("boot-summary-meta").textContent = res.duration || "";
        $("boot-summary-body").textContent = res.error
          || `Created ${res.outputPath}${res.sizeHuman ? ` (${res.sizeHuman})` : ""}.`;
        if (res.success) {
          refreshOutputImages();
          refreshCleanupUsage();
        }
        notifyIfUnfocused(
          res.success ? "QCOW2 conversion complete" : "QCOW2 conversion failed",
          res.error || res.outputPath || ""
        );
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
        notifyIfUnfocused(
          res.success ? "USB flash complete" : "USB flash failed",
          res.error || res.devicePath || ""
        );
      });

      rt().EventsOn("clean:line", (l) => appendLineTo($("clean-terminal"), l));
      rt().EventsOn("clean:status", setCleanRunning);
      rt().EventsOn("clean:complete", showCleanSummary);
      rt().EventsOn("theme:changed", (scheme) => {
        themeEventReceived = true;
        applyTheme(scheme);
      });
    }
    lightMedia.addEventListener("change", () => {
      if (!systemThemeOverride) applyTheme("");
    });

    $("subcommand").addEventListener("change", syncStageFlags);
    $("skipImages").addEventListener("change", syncStageFlags);
    $("customDir").addEventListener("change", () => inspectCustomProfile($("customDir").value));
    $("resume").addEventListener("change", () => {
      if ($("resume").checked) $("forceSeeds").checked = false;
    });
    $("forceSeeds").addEventListener("change", () => {
      if ($("forceSeeds").checked) $("resume").checked = false;
    });
    $("bootloader").addEventListener("change", () => syncBootFilesystemOptions());
    $("encryption").addEventListener("change", () => {
      $("encKeyField").hidden = !$("encryption").checked;
    });
    $("outputDir").addEventListener("input", syncOutputDirLabels);
    $("outputDir").addEventListener("change", () => { syncOutputDirLabels(); refreshOutputImages(); refreshCleanupUsage(); });
    $("btn-open-output-sidebar").addEventListener("click", () => openOutputDir($("terminal")));
    $("btn-open-output-build").addEventListener("click", () => openOutputDir($("terminal")));
    $("btn-boot-open-output").addEventListener("click", () => openOutputDir($("boot-terminal")));
    $("btn-flash-open-output").addEventListener("click", () => openOutputDir($("flash-terminal")));
    $("cacheDir").addEventListener("change", () => {
      resetWorkspaceCacheState();
      refreshCleanupUsage();
      refreshWorkspaceCaches();
      startResourceRefresh();
    });
    const bindVMKnob = (rangeId, numId) => {
      const rangeEl = $(rangeId);
      const numEl = $(numId);
      if (!rangeEl || !numEl) return;
      rangeEl.addEventListener("input", () => {
        numEl.value = rangeEl.value;
        syncVMKnobs(false);
      });
      rangeEl.addEventListener("change", () => syncVMKnobs(true));
      numEl.addEventListener("input", () => syncVMKnobs(true));
      numEl.addEventListener("change", () => syncVMKnobs(true));
    };
    bindVMKnob("vmMemoryRange", "vmMemoryGiB");
    bindVMKnob("vmCPUsRange", "vmCPUs");
    bindVMKnob("bootMemoryRange", "bootMemoryGiB");
    bindVMKnob("bootCPUsRange", "bootCPUs");
    $("diskSizeGiB").addEventListener("input", updateGrowWorkspaceButton);
    $("diskSizeGiB").addEventListener("change", refreshCleanupUsage);
    $("btn-grow-workspace").addEventListener("click", async () => {
      if (buildRunning || cleanRunning) return;
      const diskGiB = parseStrictInt($("diskSizeGiB"));
      const { min, max } = readInputBounds($("diskSizeGiB"), 20, 2048);
      if (!Number.isInteger(diskGiB) || diskGiB < min || diskGiB > max) {
        appendLineTo($("terminal"), `[error] Disk (GiB) must be a whole number between ${min} and ${max}.`);
        return;
      }
      const cfg = readForm();
      cfg.diskSizeGiB = diskGiB;
      const epoch = cacheEpoch;
      const resizeOnly = !!(lastCleanupUsage && lastCleanupUsage.workspaceExists && diskGiB * GIB_BYTES === (lastCleanupUsage.workspaceVirtual || 0));
      const logEl = $("terminal");
      appendLineTo(logEl, resizeOnly
        ? `[ui] Resizing btrfs filesystem inside workspace.img to fill ${cfg.diskSizeGiB} GiB...`
        : `[ui] Growing workspace.img and btrfs filesystem to ${cfg.diskSizeGiB} GiB...`);
      setBuildRunning(true, "grow-workspace");
      let growFailed = false;
      try {
        const u = await goApp().GrowWorkspace(cfg);
        if (epoch === cacheEpoch && $("cacheDir").value.trim() === cfg.cacheDir && $("outputDir").value.trim() === cfg.outputDir && $("localRepoPath").value.trim() === cfg.localRepoPath) {
          ++usageReqId;
          const ws = applyCleanupUsage(u, cleanupUsageKey(cfg.cacheDir, cfg.outputDir, cfg.localRepoPath));
          appendLineTo(logEl, `[ui] Workspace resized: ${ws.freeText} (${ws.subText}).`);
        } else {
          appendLineTo(logEl, "[ui] Workspace resize finished.");
        }
        await refreshWorkspaceCaches();
      } catch (err) {
        growFailed = true;
        appendLineTo(logEl, `[error] Grow workspace failed: ${err}`);
        if (epoch === cacheEpoch && $("cacheDir").value.trim() === cfg.cacheDir && $("outputDir").value.trim() === cfg.outputDir && $("localRepoPath").value.trim() === cfg.localRepoPath) {
          refreshCleanupUsage();
        }
      } finally {
        if (growFailed && goApp() && goApp().GetStatus) {
          try {
            const st = await goApp().GetStatus();
            if (st) setBuildRunning(!!st.running, st.action || "");
          } catch (_) {
            if (stage0Action === "grow-workspace") setBuildRunning(false, "");
          }
        } else if (stage0Action === "grow-workspace") {
          setBuildRunning(false, "");
        }
      }
    });
    $("chrootSelect").addEventListener("change", syncStage0Controls);
    $("localRepoPath").addEventListener("change", () => {
      const repo = $("localRepoPath").value.trim();
      lastCleanupUsage = null;
      lastCleanupUsageKey = "";
      refreshFlavors(repo);
      refreshVariants(repo);
      refreshDefaultBootloader(repo);
      refreshCleanupUsage();
    });
    $("flashConfirm").addEventListener("change", updateFlashButton);
    $("flashImageSelect").addEventListener("change", () => {
      const hint = $("flash-verify-hint");
      if (hint) { hint.hidden = true; hint.textContent = ""; }
      updateFlashButton();
    });
    $("flashDeviceSelect").addEventListener("change", () => { updateMountedWarning(); updateFlashButton(); });

    for (const btn of document.querySelectorAll("[data-browse]")) {
      btn.addEventListener("click", async () => {
        const target = btn.getAttribute("data-browse");
        try {
          const picked = await goApp().BrowseDirectory("Select directory", $(target).value);
          if (picked) {
            $(target).value = picked;
            if (target === "outputDir") { syncOutputDirLabels(); refreshOutputImages(); refreshCleanupUsage(); }
            if (target === "cacheDir") {
              resetWorkspaceCacheState();
              refreshCleanupUsage();
              refreshWorkspaceCaches();
            }
            if (target === "localRepoPath") {
              lastCleanupUsage = null;
              lastCleanupUsageKey = "";
              refreshFlavors(picked);
              refreshVariants(picked);
              refreshDefaultBootloader(picked);
              refreshCleanupUsage();
            }
            if (target === "customDir") {
              inspectCustomProfile(picked);
            }
            scheduleSessionSave();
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
          resetWorkspaceCacheState();
          await Promise.all([
            refreshFlavors(res.config.localRepoPath, res.config.flavors, res.config.subcommand, res.config.onlyVariants),
            refreshVariants(res.config.localRepoPath, res.config.onlyVariants, res.config.skipVariants),
          ]);
          applyForm(res.config);
          saveSessionNow();
          appendLineTo($("terminal"), `[ui] Loaded configuration profile: ${res.path}`);
          refreshOutputImages();
          refreshCleanupUsage();
          refreshWorkspaceCaches();
        }
      } catch (err) {
        appendLineTo($("terminal"), `[error] Load failed: ${err}`);
      }
    });

    $("btn-save").addEventListener("click", async () => {
      try {
        const cfg = readForm();
        const saved = await goApp().SaveConfigFile(cfg);
        if (saved) {
          saveSessionNow();
          appendLineTo($("terminal"), `[ui] Saved config to ${saved}`);
        }
      } catch (err) {
        appendLineTo($("terminal"), `[error] Save failed: ${err}`);
      }
    });

    let shareResetTimer = null;
    $("btn-share").addEventListener("click", async () => {
      const btn = $("btn-share");
      try {
        const text = await goApp().RenderSanitizedConfig(readForm());
        const ok = await copyText(text, $("terminal"), "Sanitized config (EncryptionKey and host paths redacted)");
        if (ok) {
          if (shareResetTimer) clearTimeout(shareResetTimer);
          btn.textContent = "Copied!";
          shareResetTimer = setTimeout(() => {
            btn.textContent = "Share Config";
            shareResetTimer = null;
          }, 1500);
        }
      } catch (err) {
        appendLineTo($("terminal"), `[error] Share failed: ${err}`);
      }
    });

    const launchStage0 = async (action, cfg, fn) => {
      if (buildRunning || cleanRunning) return;
      saveSessionNow();
      $("summary-card").hidden = true;
      setBuildRunning(true, action);
      try {
        await fn(cfg);
      } catch (err) {
        setBuildRunning(false, "");
        appendLineTo($("terminal"), `[error] ${err}`);
      }
    };

    const startStage0 = async (action, fn) => {
      if (buildRunning || cleanRunning) return;
      const cfg = readForm();
      if (action === "build" && cfg.flavors.length === 0) {
        const hasVariantOnly = (cfg.subcommand === "releases" || cfg.subcommand === "images") && Array.isArray(cfg.onlyVariants) && cfg.onlyVariants.length > 0;
        const hasAnySelectable = knownFlavors.length > 0 || knownVariants.length > 0;
        if (!hasVariantOnly && (cfg.subcommand !== "images" || hasAnySelectable)) {
          appendLineTo($("terminal"), (cfg.subcommand === "releases" || cfg.subcommand === "images")
            ? "[error] Select at least one flavor or variant."
            : "[error] Select at least one flavor.");
          return;
        }
      }
      if (action === "build" && goApp().CheckCompileFlagsConflict) {
        try {
          const conflict = await goApp().CheckCompileFlagsConflict(cfg);
          if (conflict && conflict.hasConflict) {
            openFlagsConflictModal(cfg, conflict);
            return;
          }
        } catch (err) {
          appendLineTo($("terminal"), `[error] Failed to check compile settings: ${err}`);
          return;
        }
      }
      await launchStage0(action, cfg, fn);
    };

    $("btn-flags-revert").addEventListener("click", () => {
      if (flagsModalBusy || !pendingFlagsConflict) return;
      const prev = pendingFlagsConflict.conflict.previous;
      applyCompileSettings(prev);
      closeFlagsConflictModal(true);
      appendLineTo($("terminal"), "[ui] Reverted compile settings to match existing build artifacts.");
    });
    $("btn-flags-clean-build").addEventListener("click", async () => {
      if (flagsModalBusy || !pendingFlagsConflict) return;
      const { cfg } = pendingFlagsConflict;
      flagsModalBusy = true;
      $("btn-flags-revert").disabled = true;
      $("btn-flags-clean-build").disabled = true;
      $("btn-flags-clean-build").textContent = "Cleaning…";
      try {
        await goApp().CleanForCompileFlagsChange(cfg);
        closeFlagsConflictModal();
        resetWorkspaceCacheState();
        refreshCleanupUsage();
        refreshWorkspaceCaches();
        $("resume").checked = false;
        cfg.resume = false;
        appendLineTo($("terminal"), "[ui] Cleaned existing artifacts; starting a fresh build.");
        await launchStage0("build", cfg, (c) => goApp().StartBuild(c));
      } catch (err) {
        flagsModalBusy = false;
        $("btn-flags-revert").disabled = false;
        $("btn-flags-clean-build").disabled = false;
        $("btn-flags-clean-build").textContent = "Clean Artifacts & Start Afresh";
        if ($("flags-modal-error")) {
          $("flags-modal-error").hidden = false;
          $("flags-modal-error").textContent = `Cleanup failed: ${err}`;
        }
        appendLineTo($("terminal"), `[error] Cleanup failed: ${err}`);
      }
    });
    document.addEventListener("keydown", (ev) => {
      if (ev.key === "Escape" && pendingFlagsConflict && !flagsModalBusy) {
        closeFlagsConflictModal(true);
      }
    });

    $("btn-build").addEventListener("click", () => startStage0("build", (cfg) => goApp().StartBuild(cfg)));
    $("btn-check").addEventListener("click", () => startStage0("check", (cfg) => goApp().RunEnvCheck(cfg)));
    $("btn-chroot-refresh").addEventListener("click", () => triggerWorkspaceRefresh($("terminal")));
    $("btn-open-shell").addEventListener("click", async () => {
      const target = $("chrootSelect").value;
      if (!target) return;
      try {
        await goApp().OpenChrootShell(readForm(), target);
        appendLineTo($("terminal"), `[ui] Opened interactive chroot shell for ${target}.`);
      } catch (err) {
        appendLineTo($("terminal"), `[error] Open shell failed: ${err}`);
      }
    });
    $("btn-stage0-shell").addEventListener("click", async () => {
      try {
        await goApp().OpenStage0Shell(readForm());
        appendLineTo($("terminal"), "[ui] Opened interactive Stage 0 shell.");
      } catch (err) {
        appendLineTo($("terminal"), `[error] Open Stage 0 shell failed: ${err}`);
      }
    });
    for (const el of document.querySelectorAll(".clean-target")) {
      el.addEventListener("change", syncStage0Controls);
    }
    $("btn-clean-chroots-refresh").addEventListener("click", () => triggerWorkspaceRefresh($("clean-terminal")));
    $("btn-clean-chroots-all").addEventListener("click", () => {
      uncheckedCleanChroots.clear();
      renderCleanSubLists();
      syncStage0Controls();
    });
    $("btn-clean-chroots-none").addEventListener("click", () => {
      for (const c of cachedChroots) uncheckedCleanChroots.add(c.name);
      renderCleanSubLists();
      syncStage0Controls();
    });
    $("btn-clean-images-refresh").addEventListener("click", () => triggerWorkspaceRefresh($("clean-terminal")));
    $("btn-clean-images-all").addEventListener("click", () => {
      uncheckedCleanImages.clear();
      renderCleanSubLists();
      syncStage0Controls();
    });
    $("btn-clean-images-none").addEventListener("click", () => {
      for (const img of cachedStage0Images) uncheckedCleanImages.add(img.name);
      renderCleanSubLists();
      syncStage0Controls();
    });
    $("btn-clean-refresh").addEventListener("click", () => {
      refreshCleanupUsage();
      refreshWorkspaceCaches();
      startResourceRefresh();
    });
    $("btn-clean-select-ws").addEventListener("click", () => {
      for (const el of document.querySelectorAll('.clean-target[data-scope="workspace"]')) el.checked = true;
      uncheckedCleanChroots.clear();
      uncheckedCleanImages.clear();
      renderCleanSubLists();
      syncStage0Controls();
    });
    $("btn-clean-clear-sel").addEventListener("click", () => {
      for (const el of document.querySelectorAll(".clean-target")) el.checked = false;
      syncStage0Controls();
    });
    $("btn-clean-start").addEventListener("click", async () => {
      if (buildRunning || cleanRunning) return;
      const targets = selectedCleanTargets();
      if (targets.length === 0) return;
      const chrootSel = resolveCleanSubSelection("chroots", cachedChroots, "clean-chroot-item");
      if (!chrootSel.valid) {
        appendLineTo($("clean-terminal"), "[error] Select at least one seed chroot or uncheck Seed chroots.");
        return;
      }
      const imageSel = resolveCleanSubSelection("images", cachedStage0Images, "clean-image-item");
      if (!imageSel.valid) {
        appendLineTo($("clean-terminal"), "[error] Select at least one staged image or uncheck Stage 0 image staging.");
        return;
      }
      const cfg = readForm();
      const cleansHostCaches = document.querySelector('.clean-target[data-scope="host-cache"]:checked') !== null;
      let usageForConfirm = lastCleanupUsage;
      if (cleansHostCaches && goApp() && goApp().GetCleanupUsage) {
        const curKey = cleanupUsageKey(cfg.cacheDir, cfg.outputDir, cfg.localRepoPath);
        if (lastCleanupUsageKey !== curKey) {
          try {
            const fresh = await goApp().GetCleanupUsage(cfg.cacheDir, cfg.outputDir, cfg.localRepoPath);
            if (fresh) {
              applyCleanupUsage(fresh, curKey);
              usageForConfirm = fresh;
            }
          } catch (_) {
            usageForConfirm = null;
          }
        }
      }
      const hostCachePaths = {
        "host-binpkgs": usageForConfirm && usageForConfirm.binpkgsPath,
        "host-distfiles": usageForConfirm && usageForConfirm.distfilesPath,
        "host-downloads": usageForConfirm && usageForConfirm.downloadsPath,
      };
      const desc = targets.map((t) => {
        if (t === "chroots") {
          return chrootSel.items.length > 0
            ? `chroots (${chrootSel.items.join(", ")})`
            : "chroots (all under out/seeder/chroots, incl. *.ostree_rootfs)";
        }
        if (t === "images") {
          return imageSel.items.length > 0
            ? `images (${imageSel.items.join(", ")})`
            : "images (all under out/images)";
        }
        if (hostCachePaths[t]) return `${t} (${hostCachePaths[t]})`;
        return t;
      });
      const cacheNote = cleansHostCaches
        ? "Selected host Portage caches will be deleted and must be re-downloaded or recompiled on future builds."
        : "Host binpkgs, distfiles, and downloads will be preserved.";
      if (!confirm(`Clean selected target(s): ${desc.join(", ")}?\n\n${cacheNote}`)) return;
      if (buildRunning || cleanRunning) return;
      $("clean-summary").hidden = true;
      setCleanRunning(true);
      try {
        await goApp().StartClean({
          config: cfg,
          targets,
          cleanChroots: chrootSel.items,
          cleanImages: imageSel.items,
        });
      } catch (err) {
        if (!buildRunning) setCleanRunning(false);
        appendLineTo($("clean-terminal"), `[error] ${err}`);
      }
    });
    $("btn-clean-stop").addEventListener("click", () => goApp().StopBuild());
    $("btn-clean-copy").addEventListener("click", () => copyText($("clean-terminal").innerText, $("clean-terminal"), "Cleanup log"));
    $("btn-clean-clear").addEventListener("click", () => {
      const t = $("clean-terminal");
      t.textContent = "";
      if (t._resetSearch) t._resetSearch();
    });
    $("btn-wipe-cache").addEventListener("click", async () => {
      const dir = $("cacheDir").value.trim();
      if (!dir) {
        appendLineTo($("clean-terminal"), "[error] Cache Dir is empty.");
        return;
      }
      if (!confirm(`Delete workspace.img inside ${dir}?`)) return;
      try {
        await goApp().WipeWorkspaceCache(dir);
        appendLineTo($("clean-terminal"), `[ui] Removed workspace.img from ${dir}`);
        resetWorkspaceCacheState();
        refreshCleanupUsage();
        refreshWorkspaceCaches();
      } catch (err) {
        appendLineTo($("clean-terminal"), `[error] ${err}`);
      }
    });
    $("btn-stop").addEventListener("click", () => goApp().StopBuild());
    $("btn-clear").addEventListener("click", () => {
      const t = $("terminal");
      t.textContent = "";
      if (t._resetSearch) t._resetSearch();
    });
    $("btn-copy").addEventListener("click", () => copyText($("terminal").innerText, $("terminal"), "Console output"));

    $("bootImageSelect").addEventListener("change", syncBootSnapshotControl);
    $("bootDisplayMode").addEventListener("change", syncBootControls);
    $("bootNetworkMode").addEventListener("change", syncBootControls);
    $("commonFlagsPreset").addEventListener("change", () => {
      const val = $("commonFlagsPreset").value;
      if (val) $("commonFlags").value = val;
      syncCompileFlagsHint();
    });
    $("commonFlags").addEventListener("input", () => {
      syncCommonFlagsPreset();
      syncCompileFlagsHint();
    });
    $("useKVM").addEventListener("change", syncCompileFlagsHint);
    $("extraPkgFlavor").addEventListener("change", () => {
      const sel = $("extraPkgFlavor");
      $("extraPkgInput").value = extraPackagesByFlavor[sel.value] || "";
      syncStageFlags();
    });
    $("extraPkgInput").addEventListener("input", () => {
      saveCurrentExtraPkgInput();
      renderExtraPkgSummary();
    });
    $("btn-boot-refresh").addEventListener("click", refreshOutputImages);
    $("btn-boot-browse").addEventListener("click", async () => {
      try {
        const picked = await goApp().BrowseImageFile("Select Bootable Image", BOOT_FILE_FILTER);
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
      if (bootRunning || convertRunning || !qemuFound) return;
      saveSessionNow();
      $("boot-summary").hidden = true;
      setBootRunning(true);
      try {
        await goApp().StartTestVM({
          imagePath: $("bootImageSelect").value,
          displayMode: $("bootDisplayMode").value,
          gpuModel: $("bootGpuModel").value,
          networkMode: $("bootNetworkMode").value,
          bridgeName: $("bootBridgeName").value.trim(),
          audioBackend: $("bootAudioBackend").value,
          sharedDir: $("bootSharedDir").value.trim(),
          usbTablet: $("bootUsbTablet").checked,
          enableTPM: $("bootEnableTPM").checked,
          memoryGiB: readStrictKnobInt("bootMemoryGiB", 0),
          cpus: readStrictKnobInt("bootCPUs", 0),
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
    $("btn-boot-convert").addEventListener("click", async () => {
      if (bootRunning || convertRunning || convertPending || !qemuImgFound) return;
      const imagePath = $("bootImageSelect").value;
      const outputDir = $("outputDir").value.trim();
      const cacheDir = $("cacheDir").value.trim();
      const compress = $("convertCompress").checked;
      if (!isConvertibleImagePath(imagePath)) {
        appendLineTo($("boot-terminal"), `[error] Select an .img, ${COMPRESSED_RAW_EXTS.join(", ")} image to convert.`);
        return;
      }
      convertPending = true;
      syncBootControls();
      let started = false;
      try {
        const preview = await goApp().PreviewConvertQCOW2(imagePath, outputDir);
        if (preview && preview.error) {
          appendLineTo($("boot-terminal"), `[error] ${preview.error}`);
          return;
        }
        if (preview && preview.exists && !confirm(`Overwrite existing QCOW2 file?\n\n${preview.outputPath}`)) {
          return;
        }
        if (bootRunning || convertRunning) return;
        $("boot-summary").hidden = true;
        started = true;
        convertPending = false;
        setConvertRunning(true);
        await goApp().StartConvertQCOW2({
          imagePath,
          outputDir,
          cacheDir,
          compress,
          overwrite: !!(preview && preview.exists),
        });
      } catch (err) {
        if (started) setConvertRunning(false);
        appendLineTo($("boot-terminal"), `[error] ${err}`);
      } finally {
        if (convertPending) {
          convertPending = false;
          syncBootControls();
        }
      }
    });
    $("btn-boot-stop").addEventListener("click", () => {
      if (convertRunning) goApp().StopConvert();
      else goApp().StopTestVM();
    });
    $("btn-boot-copy").addEventListener("click", () => copyText($("boot-terminal").innerText, $("boot-terminal"), "Test VM console output"));
    $("btn-boot-clear").addEventListener("click", () => {
      const t = $("boot-terminal");
      t.textContent = "";
      if (t._resetSearch) t._resetSearch();
    });

    $("btn-flash-img-refresh").addEventListener("click", refreshOutputImages);
    $("btn-flash-dev-refresh").addEventListener("click", refreshUSBDevices);
    $("btn-flash-browse").addEventListener("click", async () => {
      try {
        const picked = await goApp().BrowseImageFile("Select Flashable Image", FLASH_FILE_FILTER);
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
    $("btn-flash-copy").addEventListener("click", () => copyText($("flash-terminal").innerText, $("flash-terminal"), "USB flash log"));
    $("btn-flash-clear").addEventListener("click", () => {
      const t = $("flash-terminal");
      t.textContent = "";
      if (t._resetSearch) t._resetSearch();
    });
    bindNewBacklogControls();
    for (const id of ["terminal", "boot-terminal", "flash-terminal", "clean-terminal"]) {
      attachConsoleSearch(id);
    }
    document.addEventListener("visibilitychange", () => {
      if (resourceRefreshTimer !== null && !document.hidden) refreshLiveResources();
    });
    window.addEventListener("beforeunload", () => {
      stopResourceRefresh();
      if (sessionSaveTimer !== null) {
        clearTimeout(sessionSaveTimer);
        sessionSaveTimer = null;
        saveSessionNow();
      }
    });
    const handleSessionChange = (ev) => {
      const target = ev && ev.target;
      if (!target || target.type === "password" || target.closest("#tab-flash, #tab-cleanup")) return;
      scheduleSessionSave();
    };
    document.addEventListener("change", handleSessionChange);
    document.addEventListener("input", handleSessionChange);
  }

  async function init() {
    if (!goApp() || !rt()) {
      appendLineTo($("terminal"), "[ui] Waiting for Wails runtime...");
      return;
    }
    bindEvents();
    if (goApp().GetSystemTheme) {
      goApp().GetSystemTheme().then((sysTheme) => {
        if (!themeEventReceived) applyTheme(sysTheme);
      }).catch(() => {});
    }
    try {
      const loadCfg = goApp().LoadSessionConfig ? goApp().LoadSessionConfig() : goApp().DefaultConfig();
      const [cfg, defaults, pf, status, imgOpts, seedOpts] = await Promise.all([
        loadCfg,
        goApp().DefaultConfig(),
        goApp().Preflight(),
        goApp().GetStatus(),
        goApp().GetImagerOptions ? goApp().GetImagerOptions() : Promise.resolve(null),
        goApp().GetSeederOptions ? goApp().GetSeederOptions() : Promise.resolve(null),
      ]);
      if (imgOpts) {
        imagerOptions = imgOpts;
        populateSelectOptions("bootloader", imgOpts.bootloaders, "Default (from matrixos.conf)");
      }
      if (seedOpts) {
        seederOptions = seedOpts;
        populateCommonFlagsPresets(seedOpts);
      }
      const base = defaults || cfg;
      if (base && base.diskSizeGiB) defaultDiskSizeGiB = base.diskSizeGiB;
      if (base && base.vmMemoryGiB) defaultVMMemoryGiB = base.vmMemoryGiB;
      if (base && base.vmCPUs) defaultVMCPUs = base.vmCPUs;
      if (base && base.bootMemoryGiB) defaultBootMemoryGiB = base.bootMemoryGiB;
      if (base && base.bootCPUs) defaultBootCPUs = base.bootCPUs;
      await Promise.all([
        refreshFlavors(cfg.localRepoPath, cfg.flavors, cfg.subcommand, cfg.onlyVariants),
        refreshVariants(cfg.localRepoPath, cfg.onlyVariants, cfg.skipVariants),
      ]);
      setHostLimits(pf);
      applyForm(cfg);
      renderPreflight(pf);
      sessionInitialized = true;
      setBuildRunning(status.running, status.action);
      refreshDiskWarnings();
      refreshOutputImages();
      refreshUSBDevices();
      refreshCleanupUsage();
      refreshWorkspaceCaches();
      startResourceRefresh();
    } catch (err) {
      appendLineTo($("terminal"), `[error] Initialization failed: ${err}`);
    }
  }

  let lastPreflightWarnings = [];
  let lastDiskWarnings = [];

  function renderWarningsBox() {
    const warnBox = $("warnings-box");
    if (!warnBox) return;
    const all = lastPreflightWarnings.concat(lastDiskWarnings);
    warnBox.textContent = "";
    if (all.length === 0) {
      warnBox.hidden = true;
      return;
    }
    warnBox.hidden = false;
    all.forEach((w, idx) => {
      if (idx > 0) warnBox.appendChild(document.createElement("br"));
      warnBox.appendChild(document.createTextNode(w));
    });
  }

  async function refreshDiskWarnings() {
    if (!goApp() || !goApp().CheckBuildDiskSpace) return;
    try {
      const list = await goApp().CheckBuildDiskSpace(readForm());
      lastDiskWarnings = Array.isArray(list) ? list : [];
      renderWarningsBox();
    } catch (_) {}
  }

  function updateBuildProgress(p) {
    const bar = $("build-progress-bar");
    if (!bar || !p || !p.stage) return;
    bar.hidden = false;
    const order = ["seeds", "releases", "images"];
    const curIdx = p.stage === "done" ? order.length : order.indexOf(p.stage);
    for (const step of bar.querySelectorAll(".bp-step")) {
      const idx = order.indexOf(step.getAttribute("data-stage"));
      step.classList.toggle("done", idx >= 0 && idx < curIdx);
      step.classList.toggle("active", p.stage !== "done" && idx === curIdx);
    }
    const detail = $("build-progress-detail");
    if (detail) detail.textContent = p.detail || (p.stage === "done" ? "done" : "");
  }

  function hideBuildProgress() {
    const bar = $("build-progress-bar");
    if (bar) bar.hidden = true;
  }

  function notifyIfUnfocused(title, body) {
    if (!goApp() || !goApp().Notify) return;
    if (!document.hidden && document.hasFocus()) return;
    goApp().Notify(title, body || "").catch(() => {});
  }

  function setHint(el, text, kind) {
    if (!el) return;
    el.hidden = !text;
    el.textContent = text || "";
    el.classList.remove("verify-ok", "verify-err");
    if (kind === "ok") el.classList.add("verify-ok");
    if (kind === "err") el.classList.add("verify-err");
  }

  function attachConsoleSearch(termId) {
    const term = $(termId);
    if (!term || !term.parentElement) return;
    const wrap = term.parentElement;
    const tools = wrap.querySelector(".terminal-tools");
    const findBar = document.createElement("div");
    findBar.className = "console-find-bar";
    findBar.hidden = true;

    const inp = document.createElement("input");
    inp.type = "text";
    inp.placeholder = "Find in log…";
    const countEl = document.createElement("span");
    countEl.className = "console-find-count";
    countEl.textContent = "0/0";
    const mkBtn = (label, fn) => {
      const b = document.createElement("button");
      b.type = "button";
      b.className = "btn btn-small";
      b.textContent = label;
      b.addEventListener("click", fn);
      return b;
    };

    let matches = [];
    let matchIdx = -1;
    term._resetSearch = () => {
      matches = [];
      matchIdx = -1;
      countEl.textContent = "0/0";
    };
    const scrollToMatch = (idx) => {
      if (idx < 0 || idx >= matches.length) return;
      matchIdx = idx;
      countEl.textContent = `${matchIdx + 1}/${matches.length}`;
      const el = matches[matchIdx];
      if (el && el.scrollIntoView) {
        el.scrollIntoView({ block: "center" });
      }
    };
    const runSearch = (needle, isRegex) => {
      matches = [];
      matchIdx = -1;
      const children = Array.from(term.children);
      if (needle) {
        for (const el of children) {
          const txt = el.textContent || "";
          const hit = isRegex ? needle.test(txt) : txt.toLowerCase().includes(needle.toLowerCase());
          if (hit) matches.push(el);
        }
      }
      if (matches.length > 0) scrollToMatch(0);
      else countEl.textContent = "0/0";
    };

    findBar.appendChild(inp);
    findBar.appendChild(countEl);
    findBar.appendChild(mkBtn("Prev", () => {
      if (matches.length > 0) scrollToMatch((matchIdx - 1 + matches.length) % matches.length);
    }));
    findBar.appendChild(mkBtn("Next", () => {
      if (matches.length > 0) scrollToMatch((matchIdx + 1) % matches.length);
    }));
    findBar.appendChild(mkBtn("Err", () => {
      inp.value = "";
      runSearch(/(ERROR|FAIL|FAILED|fatal|panic)\b|\[error\]/i, true);
    }));
    findBar.appendChild(mkBtn("×", () => { findBar.hidden = true; }));

    const toggle = () => {
      findBar.hidden = !findBar.hidden;
      if (!findBar.hidden) inp.focus();
    };
    inp.addEventListener("input", () => runSearch(inp.value, false));
    inp.addEventListener("keydown", (ev) => {
      if (ev.key === "Enter") {
        ev.preventDefault();
        if (matches.length > 0) scrollToMatch((matchIdx + 1) % matches.length);
        else runSearch(inp.value, false);
      } else if (ev.key === "Escape") {
        findBar.hidden = true;
      }
    });
    if (tools) tools.insertBefore(mkBtn("Find", toggle), tools.firstChild);
    wrap.insertBefore(findBar, term);
    term.tabIndex = 0;
    term.addEventListener("keydown", (ev) => {
      if ((ev.ctrlKey || ev.metaKey) && ev.key.toLowerCase() === "f") {
        ev.preventDefault();
        findBar.hidden = false;
        inp.focus();
      }
    });
  }

  function collectVectorFlashReq(dryRun) {
    const custom = ($("vflashCustomDir") && $("vflashCustomDir").value.trim()) || $("customDir").value.trim();
    return {
      localRepoPath: $("localRepoPath").value.trim(),
      installDevice: $("vflashWholeDev").value.trim(),
      efiDevicePath: $("vflashEfiDev").value.trim(),
      bootDevicePath: $("vflashBootDev").value.trim(),
      rootDevicePath: $("vflashRootDev").value.trim(),
      ref: $("vflashRef").value.trim(),
      ostreeRepo: $("vflashOstreeRepo").value.trim(),
      customDir: custom,
      dryRun: !!dryRun,
    };
  }

  function bindNewBacklogControls() {
    for (const id of ["subcommand", "cacheDir", "outputDir"]) {
      const el = $(id);
      if (el) el.addEventListener("change", refreshDiskWarnings);
    }

    const bindClick = (id, fn) => {
      const el = $(id);
      if (el) el.addEventListener("click", fn);
    };

    bindClick("btn-flash-verify", async () => {
      const img = $("flashImageSelect").value;
      const hint = $("flash-verify-hint");
      if (!img) { setHint(hint, "Select an image first.", "err"); return; }
      setHint(hint, "Verifying…", "");
      try {
        const res = await goApp().VerifyImage(img, $("localRepoPath").value.trim());
        const parts = [res.sha256Msg];
        if (res.gpgChecked) parts.push(res.gpgMsg);
        setHint(hint, parts.join(" · "), res.ok ? "ok" : "err");
      } catch (err) {
        setHint(hint, String(err), "err");
      }
    });

    bindClick("btn-custom-skeleton", async () => {
      const dir = $("customDir").value.trim();
      if (!dir) { setHint($("customDirHint"), "Choose a Custom Profile Dir first.", "err"); return; }
      try {
        await goApp().InitCustomProfileSkeleton(dir);
        inspectCustomProfile(dir);
      } catch (err) {
        setHint($("customDirHint"), String(err), "err");
      }
    });
    const openCustom = (item) => async () => {
      const dir = $("customDir").value.trim();
      if (!dir) { setHint($("customDirHint"), "Choose a Custom Profile Dir first.", "err"); return; }
      try {
        await goApp().OpenCustomProfileItem(dir, item);
      } catch (err) {
        setHint($("customDirHint"), String(err), "err");
      }
    };
    bindClick("btn-custom-open-dir", openCustom(""));
    bindClick("btn-custom-edit-conf", openCustom("profile.conf"));
    bindClick("btn-custom-edit-flatpaks", openCustom("flatpaks.txt"));

    bindClick("btn-keygen", async () => {
      const hint = $("keys-action-hint");
      try {
        await goApp().LaunchKeygenTerminal(readForm());
        setHint(hint, "Opened key generation terminal.", "ok");
      } catch (err) {
        setHint(hint, String(err), "err");
      }
    });
    bindClick("btn-export-certs", async () => {
      const hint = $("keys-action-hint");
      try {
        const dest = await goApp().BrowseDirectory("Export public SecureBoot certs to…", "");
        if (!dest) return;
        const files = await goApp().ExportSecureBootCerts(readForm(), dest);
        setHint(hint, `Exported ${files.join(", ")} to ${dest}`, "ok");
      } catch (err) {
        setHint(hint, String(err), "err");
      }
    });

    bindClick("btn-ostree-inspect", async () => {
      const hint = $("ostree-refs-hint");
      try {
        const refs = await goApp().InspectHostOstreeRefs($("localRepoPath").value.trim());
        setHint(hint, refs && refs.length > 0 ? refs.join(", ") : "No refs found.", "ok");
      } catch (err) {
        setHint(hint, String(err), "err");
      }
    });

    const serialInp = $("boot-serial-input");
    const sendSerial = async (data) => {
      try {
        await goApp().SendTestVMInput(data);
      } catch (err) {
        appendLineTo($("boot-terminal"), `[error] ${err}`);
      }
    };
    bindClick("btn-boot-serial-send", () => {
      if (!serialInp) return;
      const val = serialInp.value;
      serialInp.value = "";
      sendSerial(val + "\n");
    });
    bindClick("btn-boot-serial-ctrlc", () => sendSerial("\x03"));
    if (serialInp) {
      serialInp.addEventListener("keydown", (ev) => {
        if (ev.key === "Enter") {
          ev.preventDefault();
          const val = serialInp.value;
          serialInp.value = "";
          sendSerial(val + "\n");
        }
      });
    }

    bindClick("btn-vflash-dryrun", async () => {
      try {
        await goApp().LaunchVectorFlash(collectVectorFlashReq(true));
        appendLineTo($("flash-terminal"), "[vector flash] Launched --dry-run preview in host terminal.");
      } catch (err) {
        appendLineTo($("flash-terminal"), `[error] ${err}`);
      }
    });
    bindClick("btn-vflash-launch", async () => {
      try {
        await goApp().LaunchVectorFlash(collectVectorFlashReq(false));
        appendLineTo($("flash-terminal"), "[vector flash] Launched in host terminal.");
      } catch (err) {
        appendLineTo($("flash-terminal"), `[error] ${err}`);
      }
    });
  }

  window.addEventListener("DOMContentLoaded", init);
})();
