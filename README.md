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

Press `tab` / `shift+tab` to move between the three panels (containers, images, details), or click a panel with the mouse. The focused panel is drawn with a thick blue border.

Press `left` / `right` to switch the container tabs: Info, Logs (live: new lines appear as the container writes them, and they follow the end unless you scroll up) and Stats (live CPU, memory, network, disk and process count, refreshed continuously; if the container restarts it keeps the last sample and recovers by itself).

In the Logs tab long lines wrap onto the next rows. Drag with the left mouse button over the logs to select text: it is highlighted and copied to the clipboard when you release the button (`pbcopy` on macOS, an OSC 52 escape elsewhere), and the tab bar shows `Copied N lines`. Wrapped rows are copied as one line. Dragging above or below the logs scrolls them. A click without dragging, `esc` (details panel focused), a resize or a reopened stream clears the selection.

Press `enter` to select a resource (container or image) and see its details. On a container, `enter` also moves the focus to the details panel.

Clicking a container or image row does the same as moving the cursor there and pressing `enter` (on a container the focus moves to the details panel). Clicking a project header, the table title or empty space only focuses the pane.

The images pane also lists dangling images, the ones with no tag (they show `◌ name` with tag `<none>`, and the title counts them: `Images · 2 dangling`). With the images pane focused, `d` deletes the selected dangling image and `p` deletes all of them, after a confirmation (`y` confirms, `n` or `esc` cancels). Images used by a container (running or not) are never deleted: `d` answers `In use by <container>` and `p` skips them. Tagged images cannot be deleted from the app.

Press `?` to open a modal with all keyboard shortcuts (`esc` or `?` closes it).

On a selected container: `u` start, `s` stop, `r` restart. The list shows the change at once (`starting`, `stopping`, `restarting`) and then the real state. It also refreshes every second, so changes made from another terminal show up by themselves.

Press `q` or `ctrl+c` to exit

## Features

This is an alpha release, so you may find bugs and missing features. Currently, these are the supported features:

- viewing the state of containers
- inspecting the details of a container
- vieweing the state of images
- inspecting the details of an image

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
