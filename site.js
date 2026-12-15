// The page reads and scrolls without this file; it only adds controls and motion.
(function () {
  var reduce = window.matchMedia('(prefers-reduced-motion: reduce)').matches;
  var all = function (root, selector) { return Array.prototype.slice.call(root.querySelectorAll(selector)); };
  document.documentElement.classList.add('js');

  // Calls step every ms, paused while the pointer or focus is inside box.
  // Under reduced motion nothing advances on its own.
  function autoAdvance(box, ms, step) {
    var timer = null, hover = false, focus = false;
    function update() {
      clearInterval(timer);
      if (!reduce && !hover && !focus) timer = setInterval(step, ms);
    }
    box.addEventListener('mouseenter', function () { hover = true; update(); });
    box.addEventListener('mouseleave', function () { hover = false; update(); });
    box.addEventListener('focusin', function () { focus = true; update(); });
    box.addEventListener('focusout', function () { focus = false; update(); });
    update();
  }

  // Copy buttons: shown only where the clipboard API exists.
  if (navigator.clipboard) {
    all(document, '.copy').forEach(function (button) {
      button.hidden = false;
      button.addEventListener('click', function () {
        var text = button.closest('.cmd-card').querySelector('pre').textContent;
        navigator.clipboard.writeText(text).then(function () {
          button.textContent = 'Copied';
          button.classList.add('done');
          setTimeout(function () {
            button.textContent = 'Copy';
            button.classList.remove('done');
          }, 1600);
        });
      });
    });
  }

  // LLM / harness / tracker switch
  var tabs = all(document, '.switch-tab');
  var current = 0;
  function select(index) {
    current = index % tabs.length;
    tabs.forEach(function (tab, i) {
      tab.setAttribute('aria-pressed', String(i === current));
      var panel = document.getElementById(tab.getAttribute('data-panel'));
      if (panel) panel.classList.toggle('active', i === current);
    });
  }
  tabs.forEach(function (tab, i) { tab.addEventListener('click', function () { select(i); }); });
  document.querySelector('.switch-tabs').hidden = false;
  autoAdvance(document.getElementById('switch'), 3200, function () { select(current + 1); });

  // Screenshot carousel
  var carousel = document.getElementById('carousel');
  var track = carousel.querySelector('.track');
  var dots = all(carousel, '.dot');
  var count = all(carousel, '.slide').length;
  function position() { return Math.round(track.scrollLeft / (track.clientWidth || 1)); }
  function go(index) {
    var next = (index + count) % count;
    track.scrollTo({ left: next * track.clientWidth, behavior: reduce ? 'auto' : 'smooth' });
  }
  function mark() {
    var at = position();
    dots.forEach(function (dot, i) { dot.setAttribute('aria-current', String(i === at)); });
  }
  carousel.querySelector('.prev').addEventListener('click', function () { go(position() - 1); });
  carousel.querySelector('.next').addEventListener('click', function () { go(position() + 1); });
  dots.forEach(function (dot, i) { dot.addEventListener('click', function () { go(i); }); });
  track.addEventListener('scroll', mark);
  carousel.querySelector('.controls').hidden = false;
  autoAdvance(carousel, 5000, function () { go(position() + 1); });

  // Draw the stage line when it scrolls into view.
  if ('IntersectionObserver' in window) {
    var line = document.getElementById('stageLine');
    var observer = new IntersectionObserver(function (entries) {
      if (entries.some(function (entry) { return entry.isIntersecting; })) {
        line.classList.add('animate');
        observer.disconnect();
      }
    }, { threshold: 0.35 });
    observer.observe(line);
  }
})();
