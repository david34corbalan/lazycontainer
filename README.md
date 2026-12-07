# lazycontainer

A terminal UI to manage Apple Containers without stress. Written in Go with [Bubbletea](https://github.com/charmbracelet/bubbletea) 🧋

![lazycontainerdemo](https://github.com/user-attachments/assets/71220800-46e3-4932-a0c0-9e4fe55ff99b)

## Requirements

- [Apple containers](https://github.com/apple/container) CLI **0.1.0**

```sh
$ brew install container
```

## Install

### Homebrew

```sh
$ brew install lazycontainer
```

## Usage

Start the terminal UI:

```
$ lazycontainer
```

Press `key-up` ⬆️ / `key-down` ⬇️ to navigate across containers.

Containers started with docker compose are grouped by project, like a desktop app: a header per project (`▾ deploy  3/3 up`) and, below it, each service by name. Containers that were not started by compose go under `standalone`. The Info tab also shows the project and service. Press `space` on the containers list to collapse or expand the group of the selected row: a collapsed group shows only its header (`▸ deploy  3/3 up`, the count still includes the hidden containers) and stays collapsed while the list refreshes. The cursor moves to the header when you collapse and back to the container you had selected when you expand. While a collapsed header is selected no container is selected, so `u`/`s`/`r` do nothing.

Move between the three panels (containers, images, details) like lazygit: `h` / `shift+tab` go to the previous panel and `l` / `tab` to the next one (both wrap around; the arrow keys are not bound to anything on purpose), `1` / `2` / `3` jump straight to a panel and `0` focuses the details panel. `esc` in the details panel goes back to the panel that feeds it (the containers list, or the images/volumes/networks list). These keys only move the focus; clicking a panel with the mouse still focuses it too. The focused panel is drawn with a thick blue border.

Press `[` / `]` to switch the container tabs (from the containers list or from the details panel): Info, Logs (live: new lines appear as the container writes them, and they follow the end unless you scroll up), Stats (live CPU, memory, network, disk and process count; it refreshes at the pace of the CLI's own ~2 s sampling. The last sample of each container is kept in memory and shown instantly when you come back to it, marked `updating... (sample 12s ago)` until the fresh one arrives. If the container restarts it keeps the last sample, shows how old it is and recovers by itself) and Config.

Info and Config follow the selection live: move the cursor in the containers list and the details change without pressing `enter`. They also reload by themselves when the selected container changes state or restarts (seen by the 1 s list refresh); nothing is read again while nothing changed. `enter` with the details panel focused reloads the tab.

The Config tab shows the whole configuration of the container, the same JSON that `container inspect <id>` prints, with syntax colors (keys, strings, numbers, `true`/`false`/`null`). Long lines wrap to the panel width. Scroll with `up` / `down`, `pgup` / `pgdown`, `home` / `end` (details panel focused) or the mouse wheel; the scrollbar on the right shows where you are. The scroll position is kept when the same container reloads and goes to the top when you select another one. The JSON is shown as is, so environment variables (and any secret in them) are visible, as in the Info tab. You can select and copy text in this tab like in Logs: drag with the left mouse button over the JSON, it is highlighted and copied to the clipboard when you release the button, and the tab bar shows `Copied N lines`. The copied text is exactly what is highlighted: plain JSON with its indentation, no colors and no scrollbar, and the rows of a wrapped line are copied as one line. Dragging above or below the text scrolls it. Scrolling with the wheel or the keys keeps the selection on its text. A click without dragging, `esc` (details panel focused, the first press only clears), a resize, another container, a reload that changes the content, another tab or opening the keybindings menu clears the selection. The Info and Stats tabs have no selectable text.

In the Logs tab long lines wrap onto the next rows. Drag with the left mouse button over the logs to select text: it is highlighted and copied to the clipboard when you release the button (`pbcopy` on macOS, an OSC 52 escape elsewhere), and the tab bar shows `Copied N lines`. Wrapped rows are copied as one line. Dragging above or below the logs scrolls them. A click without dragging, `esc` (details panel focused), a resize or a reopened stream clears the selection.

Press `enter` to select a resource (container or image) and see its details. On a container, `enter` also moves the focus to the details panel.

Clicking a container or image row does the same as moving the cursor there and pressing `enter` (on a container the focus moves to the details panel). Clicking a project header, the table title or empty space only focuses the pane.

The images pane also lists dangling images, the ones with no tag (they show `◌ name` with tag `<none>`, and the first column header counts them: `Name · 2 dangling`). With the images pane focused, `d` deletes the selected dangling image and `p` deletes all of them, after a confirmation (`y` confirms, `n` or `esc` cancels). Images used by a container (running or not) are never deleted: `d` answers `In use by <container>` and `p` skips them. Tagged images cannot be deleted from the app.

Pane 2 has three tabs, Images, Volumes and Networks, drawn in its top border like lazygit (`┏━Images━Volumes━Networks━━┓`; the active one is highlighted). `]` / `[` with the pane focused go to the next / previous one (Images → Volumes → Networks → Images), and clicking a tab label switches to it and focuses the pane. The tab is remembered. The same `[` / `]` keys also move through the Info / Logs / Stats / Config tabs of the details panel. The Volumes view lists `container volume list` each time you switch to it and after a deletion (it is not polled). Each row shows `● in use` or `○ unused`; a volume is in use when any container, running or stopped, mounts it (the first column header counts the unused ones: `Name · 2 unused`). `enter` or a click shows its details in the third pane: status (`In use by: db (running)` or `Unused`), driver, format, capacity, creation date, mount source and labels. The capacity is the size provisioned for the volume image, not the space it uses.

The Networks tab is read-only. It lists `container network list` each time you switch to it (it is not polled). Each row shows `● name` when the network is in use or `○ name` when it is unused, and its IPv4 subnet (the header counts the unused ones: `Name · 1 unused`). A network is in use when any container, running or stopped, references it, either in its configuration or in its live status; this is recomputed from the container list every second, so a row changes as soon as a container starts, stops or changes network. `enter` or a click shows its details in the third pane: status (`In use by: web (running), db (stopped)` or `Unused`), mode, IPv4 subnet and gateway, IPv6 subnet, plugin, creation date, labels (the built-in network is marked `Role: builtin`) and options. The details are loaded when you open them and do not refresh by themselves. The app never creates, deletes or prunes networks; `d`, `p` and `space` do nothing in this tab.

To delete volumes, press `space` on a row to mark it (`✓`), then `d` deletes all marked volumes, or the selected one when none is marked. Volumes in use are never deleted: if every target is in use, `d` says which container uses each one; otherwise a confirmation lists the volumes that will be deleted (and the ones skipped), with a warning that **deleting a volume permanently destroys its data**. `y` confirms, `n` or `esc` cancels. When it ends the app lists the volumes again and reports what was really deleted and what failed. `p` does nothing for volumes: the app never prunes volumes.

Press `?` to open the keybindings menu, a modal like lazygit's. It lists the actions of the focused panel (Containers, Images, Volumes, Networks or Details) and then the Global ones: key on the left, description on the right. Move with `up`/`down` (or `j`/`k`, `pgup`/`pgdown`, `home`/`end`, `g`/`G`, the mouse wheel); the footer shows `n of N`. Press `enter` (or click a row) to run the selected action: the menu closes and the app does exactly what pressing that key would do. Actions that cannot run now (for example `d` on a tagged image, or `u` with no container selected) are dimmed, and `enter` on them keeps the menu open and says why. Rows marked with `·` are informational (mouse actions) and cannot be run. Press `/` to filter by key, description or section (`enter` keeps the filter, `esc` clears it). `esc`, `q` or `?` closes the menu; `ctrl+c` still quits.

On a selected container: `u` start, `s` stop, `r` restart. The list shows the change at once (`starting`, `stopping`, `restarting`) and then the real state. It also refreshes every second, so changes made from another terminal show up by themselves.

Press `q` or `ctrl+c` to exit

## Features

This is an alpha release, so you may find bugs and missing features. Currently, these are the supported features:

- viewing the state of containers
- inspecting the details of a container
- vieweing the state of images
- inspecting the details of an image
- viewing volumes, whether they are in use, and deleting the ones that are not
- viewing networks and whether they are in use (read-only)

## Running

1. **Clone the repository:**

   ```bash
   git clone https://github.com/andreybleme/lazycontainer
   cd lazycontainer
   ```

2. **Install dependencies:**

   Run the following command to install the necessary dependencies:

   ```bash
   go mod tidy
   ```

3. **Run the application:**

   You can run the application using the following command:

   ```bash
   go run cmd/main.go
   ```

## Contributing

Contributions are welcome! Feel free to submit a pull request or open an issue for any suggestions or improvements.

## License

This project is licensed under the MIT License. See the LICENSE file for more details.
