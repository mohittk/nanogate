const platformSelector = document.querySelector(".platform-selector");
const platformButtons = document.querySelectorAll("[data-select-platform]");
const platformSections = document.querySelectorAll("[data-platform]");

function selectPlatform(platform) {
  for (const section of platformSections) {
    section.hidden = section.dataset.platform !== platform;
  }
  for (const button of platformButtons) {
    button.setAttribute("aria-pressed", String(button.dataset.selectPlatform === platform));
  }
}

for (const button of platformButtons) {
  button.addEventListener("click", () => selectPlatform(button.dataset.selectPlatform));
}

selectPlatform("macos");
platformSelector.hidden = false;

for (const pre of document.querySelectorAll("#get-started .steps pre")) {
  const code = pre.querySelector("code");
  const block = document.createElement("div");
  const button = document.createElement("button");
  const feedback = document.createElement("span");
  let resetTimer;

  block.className = "copy-block";
  button.className = "copy-button";
  button.type = "button";
  button.textContent = "Copy";
  button.setAttribute("aria-label", `Copy command: ${code.textContent}`);
  feedback.className = "copy-feedback";
  feedback.setAttribute("role", "status");
  feedback.setAttribute("aria-live", "polite");

  pre.replaceWith(block);
  block.append(pre, button, feedback);

  button.addEventListener("click", async () => {
    clearTimeout(resetTimer);
    button.disabled = true;
    feedback.textContent = "";
    feedback.removeAttribute("data-error");
    try {
      if (!navigator.clipboard || !navigator.clipboard.writeText) {
        throw new Error("Clipboard API unavailable");
      }
      await navigator.clipboard.writeText(code.textContent);
      button.textContent = "Copied!";
      feedback.textContent = "Copied to clipboard.";
      resetTimer = setTimeout(() => {
        button.textContent = "Copy";
        feedback.textContent = "";
      }, 5000);
    } catch (error) {
      button.textContent = "Copy";
      feedback.dataset.error = "true";
      feedback.textContent = "Copy failed. Select the command and copy it manually.";
    } finally {
      button.disabled = false;
    }
  });
}
