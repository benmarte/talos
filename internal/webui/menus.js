
(function(){
  var MENUS="details.dd,details.picker,details.menu,details.mc-menu";
  // Move the existing switch, keeping its selection, handlers and unique IDs.
  // Local dashboards have no account, so give the switch its own disclosure.
  document.addEventListener("DOMContentLoaded", function(){
    const theme = document.querySelector('header [data-piece="theme"]');
    if (!theme) return;
    const account = document.querySelector("header .tx-who");
    const phone = window.matchMedia("(max-width:700px)");
    let menu = account;
    function placeTheme(){
      if (phone.matches) {
        if (!menu) {
          menu = document.createElement("details");
          menu.className = "mc-menu theme-menu";
          menu.innerHTML = '<summary aria-label="Theme"><svg width="20" height="20" viewBox="0 0 20 20" aria-hidden="true"><circle cx="10" cy="10" r="8" fill="none" stroke="currentColor" stroke-width="1.5"/><path fill="currentColor" d="M10 2a8 8 0 0 0 0 16Z"/></svg></summary><div class="mc-pop"></div>';
          theme.before(menu);
        }
        menu.querySelector(".mc-pop").prepend(theme);
      } else if (menu) {
        menu.after(theme);
        if (!account) {
          menu.remove();
          menu = null;
        }
      }
    }
    placeTheme();
    phone.addEventListener("change", placeTheme);
  });
  document.addEventListener("click",function(ev){
    var close=ev.target.closest&&ev.target.closest("[data-menu-close]");
    document.querySelectorAll(MENUS).forEach(function(d){
      if(d.open&&(!d.contains(ev.target)||close))d.open=false;
    });
  });
})();
